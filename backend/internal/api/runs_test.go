package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openeverest/plugin-bench/backend/internal/coordinator"
	"github.com/openeverest/plugin-bench/backend/internal/everest"
)

func TestWriteErrorReturnsJSON(t *testing.T) {
	w := httptest.NewRecorder()
	writeError(w, http.StatusBadRequest, "invalid request")

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want %d", w.Code, http.StatusBadRequest)
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json", got)
	}
	var response map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if response["error"] != "invalid request" {
		t.Fatalf("error=%q, want invalid request", response["error"])
	}
}

func TestExtractBearerToken(t *testing.T) {
	for _, test := range []struct {
		headers []string
		want    string
	}{
		{nil, ""},
		{[]string{"Bearer"}, ""},
		{[]string{"Basic token"}, ""},
		{[]string{"Bearer one two"}, ""},
		{[]string{"Bearer one", "Bearer two"}, ""},
		{[]string{"Bearer token"}, "token"},
		{[]string{"bearer token"}, "token"},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/runs", nil)
		for _, header := range test.headers {
			r.Header.Add("Authorization", header)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Body = http.NoBody
		if test.want != "" {
			r.Body = io.NopCloser(strings.NewReader(validCreateRunBody))
		}
		got, err := extractBearerToken(r)
		if got != test.want || (err != nil) != (test.want == "") {
			t.Fatalf("headers %v: token=%q, error=%v", test.headers, got, err)
		}
		w := httptest.NewRecorder()
		testAPI().createRun(w, r)
		wantStatus := http.StatusAccepted
		if test.want == "" {
			wantStatus = http.StatusUnauthorized
		}
		if w.Code != wantStatus {
			t.Fatalf("status=%d, want %d", w.Code, wantStatus)
		}
	}
}

func TestExtractDelegatedToken(t *testing.T) {
	for _, test := range []struct {
		name      string
		delegated []string
		bearer    string
		want      string
	}{
		{name: "delegated user token from core's plugin proxy", delegated: []string{"delegated"}, want: "delegated"},
		{name: "the delegated token wins", delegated: []string{"delegated"}, bearer: "Bearer direct", want: "delegated"},
		{name: "a direct request's bearer token", bearer: "Bearer direct", want: "direct"},
		{name: "an empty delegated token is refused", delegated: []string{" "}, bearer: "Bearer direct"},
		{name: "two delegated tokens are refused", delegated: []string{"one", "two"}},
		{name: "a delegated token with spaces is refused", delegated: []string{"one two"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/runs", nil)
			for _, v := range test.delegated {
				r.Header.Add("OpenEverest-Delegated-Token", v)
			}
			if test.bearer != "" {
				r.Header.Set("Authorization", test.bearer)
			}
			got, err := extractBearerToken(r)
			if got != test.want || (err != nil) != (test.want == "") {
				t.Fatalf("token=%q, error=%v, want %q", got, err, test.want)
			}
		})
	}
}

func TestCreateRunDecodesRequest(t *testing.T) {
	for _, test := range []struct {
		name, body, contentType string
		wantStatus              int
	}{
		{"valid", validCreateRunBody, "application/json", http.StatusAccepted},
		{"charset", validCreateRunBody, "application/json; charset=utf-8", http.StatusAccepted},
		{"missing instance", `{"target":{"k8sCluster":"local","namespace":"dbs"},"database":"bench","durationSeconds":30,"clients":1,"threads":1,"scale":1}`, "application/json", http.StatusBadRequest},
		{"missing database without instance default", `{"target":{"k8sCluster":"local","namespace":"dbs","instance":"postgres-1"},"durationSeconds":30,"clients":1,"threads":1,"scale":1}`, "application/json", http.StatusBadRequest},
		{"invalid options", `{"target":{"k8sCluster":"local","namespace":"dbs","instance":"postgres-1"},"database":"bench","durationSeconds":30,"clients":1,"threads":2,"scale":1}`, "application/json", http.StatusBadRequest},
		{"connection string as database", `{"target":{"k8sCluster":"local","namespace":"dbs","instance":"postgres-1"},"database":"postgres://host/db","durationSeconds":30,"clients":1,"threads":1,"scale":1}`, "application/json", http.StatusBadRequest},
		{"malformed", `{`, "application/json", http.StatusBadRequest},
		{"null", `null`, "application/json", http.StatusBadRequest},
		{"unknown field", `{"unexpected":true}`, "application/json", http.StatusBadRequest},
		{"unknown resource field", strings.TrimSuffix(validCreateRunBody, "}") + `,"resources":{"surprise":"1"}}`, "application/json", http.StatusBadRequest},
		{"multiple values", `{} {}`, "application/json", http.StatusBadRequest},
		{"wrong type", `[]`, "application/json", http.StatusBadRequest},
		{"wrong content type", `{}`, "text/plain", http.StatusUnsupportedMediaType},
		{"oversized", strings.Repeat(" ", maxCreateRunRequestBytes+1), "application/json", http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(test.body))
			r.Header.Set("Authorization", "Bearer test-token")
			r.Header.Set("Content-Type", test.contentType)
			w := httptest.NewRecorder()
			testAPI().createRun(w, r)
			if w.Code != test.wantStatus {
				t.Fatalf("status=%d, want %d; body=%s", w.Code, test.wantStatus, w.Body.String())
			}
		})
	}
}

func TestCreateRunResourceOverridesAndStatusSnapshot(t *testing.T) {
	defaults := coordinator.Resources{CPURequest: "100m", CPULimit: "1", MemoryRequest: "128Mi", MemoryLimit: "512Mi"}
	affinity := testNodeAffinity()
	affinityJSON, err := json.Marshal(affinity)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, resourceJSON string
		overrides          coordinator.Resources
		resolved           coordinator.Resources
		fail               bool
	}{
		{"omitted resources", "", coordinator.Resources{}, defaults, false},
		{"partial overrides", `,"resources":{"cpuRequest":"500m","memoryLimit":"1Gi"}`, coordinator.Resources{CPURequest: "500m", MemoryLimit: "1Gi"}, coordinator.Resources{CPURequest: "500m", CPULimit: "1", MemoryRequest: "128Mi", MemoryLimit: "1Gi"}, false},
		{"full overrides", `,"resources":{"cpuRequest":"500m","cpuLimit":"2","memoryRequest":"256Mi","memoryLimit":"1Gi"}`, coordinator.Resources{CPURequest: "500m", CPULimit: "2", MemoryRequest: "256Mi", MemoryLimit: "1Gi"}, coordinator.Resources{CPURequest: "500m", CPULimit: "2", MemoryRequest: "256Mi", MemoryLimit: "1Gi"}, false},
		{"failed run", `,"resources":{"cpuRequest":"250m"}`, coordinator.Resources{CPURequest: "250m"}, coordinator.Resources{CPURequest: "250m", CPULimit: "1", MemoryRequest: "128Mi", MemoryLimit: "512Mi"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := NewRunStore()
			started := make(chan coordinator.RunInput, 1)
			runner := testRunnerFunc(func(_ context.Context, options coordinator.RunInput) (coordinator.Result, error) {
				started <- options
				if test.fail {
					return coordinator.Result{}, errors.New("runner failed")
				}
				return coordinator.Result{}, nil
			})
			api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
				return testCredentials(), nil
			}, func(context.Context, string, string, string, string) error { return nil }, runner, store, context.Background(), defaults)
			body := strings.TrimSuffix(validCreateRunBody, "}") + test.resourceJSON + `,"nodeAffinity":` + string(affinityJSON) + "}"
			r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer test-token")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			api.createRun(w, r)
			if w.Code != http.StatusAccepted {
				t.Fatalf("create status=%d; body=%s", w.Code, w.Body.String())
			}
			var accepted struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil || accepted.ID == "" {
				t.Fatalf("acceptance response=%s; err=%v", w.Body.String(), err)
			}
			select {
			case options := <-started:
				if options.Resources != test.overrides {
					t.Fatalf("runner overrides=%+v; want %+v", options.Resources, test.overrides)
				}
				if !reflect.DeepEqual(options.NodeAffinity, affinity) {
					t.Fatal("resource overrides discarded the submitted node affinity")
				}
			case <-time.After(time.Second):
				t.Fatal("runner was not started")
			}
			wantStatus := RunStatusSucceeded
			if test.fail {
				wantStatus = RunStatusFailed
			}
			deadline := time.Now().Add(time.Second)
			for {
				run, err := store.Get(context.Background(), accepted.ID)
				if err == nil && run.Status == wantStatus {
					if run.Resources != test.resolved {
						t.Fatalf("stored resources=%+v; want %+v", run.Resources, test.resolved)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("run did not complete: %+v, %v", run, err)
				}
				time.Sleep(time.Millisecond)
			}
			// A later change to deployment defaults must not rewrite stored history.
			api.resourceDefaults = coordinator.Resources{CPURequest: "900m"}
			statusRequest := httptest.NewRequest(http.MethodGet, "/api/runs/"+accepted.ID, nil)
			statusRequest.Header.Set("Authorization", "Bearer test-token")
			statusRequest.SetPathValue("id", accepted.ID)
			statusWriter := httptest.NewRecorder()
			api.getRun(statusWriter, statusRequest)
			if statusWriter.Code != http.StatusOK {
				t.Fatalf("status=%d; body=%s", statusWriter.Code, statusWriter.Body.String())
			}
			var response RunStatusResponse
			if err := json.Unmarshal(statusWriter.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Status != wantStatus || response.Resources != test.resolved {
				t.Fatalf("status response=%+v; want status %s and resources %+v", response, wantStatus, test.resolved)
			}
			if !reflect.DeepEqual(&response.NodeAffinity, affinity) {
				t.Fatal("resource snapshot discarded the stored node affinity")
			}
		})
	}
}

func TestCreateRunRejectsInvalidResourcesBeforeCredentialLookup(t *testing.T) {
	defaults := coordinator.Resources{CPURequest: "100m", CPULimit: "1", MemoryRequest: "128Mi", MemoryLimit: "512Mi"}
	for _, test := range []struct{ name, resources string }{
		{"invalid cpu", `{"cpuRequest":"bad"}`},
		{"zero limit", `{"memoryLimit":"0"}`},
		{"negative request", `{"cpuRequest":"-1"}`},
		{"cpu request exceeds default limit", `{"cpuRequest":"2"}`},
		{"memory limit below default request", `{"memoryLimit":"64Mi"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			lookupCalls := 0
			store := NewRunStore()
			api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
				lookupCalls++
				return testCredentials(), nil
			}, nil, testRunner{}, store, context.Background(), defaults)
			body := strings.TrimSuffix(validCreateRunBody, "}") + `,"resources":` + test.resources + "}"
			r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer test-token")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			api.createRun(w, r)
			if w.Code != http.StatusBadRequest || lookupCalls != 0 || len(store.runs) != 0 || len(api.runSlots) != 0 {
				t.Fatalf("invalid resource handling: status=%d lookups=%d runs=%d slots=%d body=%s", w.Code, lookupCalls, len(store.runs), len(api.runSlots), w.Body.String())
			}
		})
	}
}

func TestCreateRunResolvesTargetCredentials(t *testing.T) {
	called := false
	api := newTestAPI(func(ctx context.Context, token, cluster, namespace, instance string) (*everest.Credentials, error) {
		called = true
		if ctx == nil || token != "test-token" || cluster != "local" || namespace != "dbs" || instance != "postgres-1" {
			t.Fatalf("unexpected credential lookup arguments: token=%q target=%q/%q/%q", token, cluster, namespace, instance)
		}
		return testCredentials(), nil
	}, nil, testRunner{}, NewRunStore(), context.Background(), coordinator.Resources{})
	r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(validCreateRunBody))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.createRun(w, r)
	if !called {
		t.Fatal("expected credential lookup to be called")
	}
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want %d; body=%s", w.Code, http.StatusAccepted, w.Body.String())
	}
}

func TestCreateRunStoresAndExecutesAsynchronously(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	store := NewRunStore()
	runner := testRunnerFunc(func(_ context.Context, options coordinator.RunInput) (coordinator.Result, error) {
		if options.Spec.Env["PGDATABASE"] != "bench" || options.Spec.Env["BENCH_DURATION"] != "30" {
			t.Errorf("unexpected runner inputs: database=%q duration=%s", options.Spec.Env["PGDATABASE"], options.Spec.Env["BENCH_DURATION"])
		}
		close(started)
		<-release
		return coordinator.Result{JobName: "bench-run-job", Output: "pgbench password=bench-password done"}, nil
	})
	api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
		return testCredentials(), nil
	}, nil, runner, store, context.Background(), coordinator.Resources{})
	r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(validCreateRunBody))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.createRun(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want %d; body=%s", w.Code, http.StatusAccepted, w.Body.String())
	}
	var accepted struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.ID == "" || accepted.Status != string(RunStatusRunning) {
		t.Fatalf("unexpected acceptance response: %+v", accepted)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("runner was not started")
	}
	run, err := store.Get(context.Background(), accepted.ID)
	if err != nil || run.Status != RunStatusRunning {
		t.Fatalf("run should be retained as running while runner is blocked: run=%+v err=%v", run, err)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		run, err = store.Get(context.Background(), accepted.ID)
		if err == nil && run.Status == RunStatusSucceeded {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil || run.Status != RunStatusSucceeded || run.JobName != "bench-run-job" || run.Output != "pgbench password=[REDACTED] done" {
		t.Fatalf("run completion was not stored: run=%+v err=%v", run, err)
	}
}

func TestCreateRunDefaultsToInstanceDatabase(t *testing.T) {
	store := NewRunStore()
	databases := make(chan string, 1)
	api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
		credentials := testCredentials()
		credentials.Database = "app"
		return credentials, nil
	}, nil, testRunnerFunc(func(_ context.Context, input coordinator.RunInput) (coordinator.Result, error) {
		databases <- input.Spec.Env["PGDATABASE"]
		return coordinator.Result{}, nil
	}), store, context.Background(), coordinator.Resources{})
	body := `{"target":{"k8sCluster":"local","namespace":"dbs","instance":"postgres-1"},"database":" ","durationSeconds":30,"clients":1,"threads":1,"scale":1}`
	r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.createRun(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want %d; body=%s", w.Code, http.StatusAccepted, w.Body.String())
	}
	select {
	case database := <-databases:
		if database != "app" {
			t.Fatalf("runner database=%q, want app", database)
		}
	case <-time.After(time.Second):
		t.Fatal("runner was not started")
	}
	var accepted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	run, err := store.Get(context.Background(), accepted.ID)
	if err != nil || run.Snapshot.Database != "app" {
		t.Fatalf("resolved database was not stored: run=%+v err=%v", run, err)
	}
}

func TestShutdownWaitsForActiveRuns(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
		return testCredentials(), nil
	}, nil, testRunnerFunc(func(context.Context, coordinator.RunInput) (coordinator.Result, error) {
		close(started)
		<-release
		return coordinator.Result{}, nil
	}), NewRunStore(), context.Background(), coordinator.Resources{})

	r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(validCreateRunBody))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.createRun(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status=%d, want %d", w.Code, http.StatusAccepted)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("runner was not started")
	}

	shutdown := make(chan error, 1)
	go func() {
		shutdown <- api.Shutdown(context.Background())
	}()
	select {
	case err := <-shutdown:
		t.Fatalf("Shutdown returned before the run finished: %v", err)
	case <-time.After(25 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-shutdown:
		if err != nil {
			t.Fatalf("Shutdown() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Shutdown did not wait for the active run")
	}
}

func TestShutdownRejectsNewRuns(t *testing.T) {
	api := testAPI()
	if err := api.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(validCreateRunBody))
	r.Header.Set("Authorization", "Bearer test-token")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	api.createRun(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}

func TestCreateRunMapsCredentialLookupErrors(t *testing.T) {
	for _, test := range []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"unauthorized", everest.ErrUnauthorized, http.StatusUnauthorized},
		{"forbidden", everest.ErrForbidden, http.StatusForbidden},
		{"not found", everest.ErrNotFound, http.StatusNotFound},
		{"upstream error", context.DeadlineExceeded, http.StatusGatewayTimeout},
		{"upstream failure", everest.ErrUpstream, http.StatusBadGateway},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
				return nil, test.err
			}, nil, testRunner{}, NewRunStore(), context.Background(), coordinator.Resources{})
			r := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(validCreateRunBody))
			r.Header.Set("Authorization", "Bearer test-token")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			api.createRun(w, r)
			if w.Code != test.wantStatus {
				t.Fatalf("status=%d, want %d", w.Code, test.wantStatus)
			}
			if strings.Contains(w.Body.String(), "test-token") {
				t.Fatal("response exposed the authorization token")
			}
		})
	}
}

func TestGetRun(t *testing.T) {
	tests := []struct {
		name            string
		exists          bool
		authorization   string
		accessErr       error
		omitAccessCheck bool
		status          RunStatus
		result          coordinator.Result
		runErr          string
		wantHTTP        int
		wantAccessCheck bool
	}{
		{name: "missing authorization", exists: true, wantHTTP: http.StatusUnauthorized},
		{name: "unknown ID", authorization: "Bearer test-token", wantHTTP: http.StatusNotFound},
		{name: "access check unavailable", exists: true, authorization: "Bearer test-token", omitAccessCheck: true, wantHTTP: http.StatusServiceUnavailable},
		{name: "target access denied", exists: true, authorization: "Bearer test-token", accessErr: everest.ErrForbidden, wantHTTP: http.StatusForbidden, wantAccessCheck: true},
		{name: "running status", exists: true, authorization: "Bearer test-token", status: RunStatusRunning, wantHTTP: http.StatusOK, wantAccessCheck: true},
		{name: "successful result", exists: true, authorization: "Bearer test-token", status: RunStatusSucceeded, result: coordinator.Result{JobName: "bench-job", Output: "sanitized log", OutputTruncated: true}, wantHTTP: http.StatusOK, wantAccessCheck: true},
		{name: "failed result", exists: true, authorization: "Bearer test-token", status: RunStatusFailed, result: coordinator.Result{JobName: "failed-job", Output: "partial sanitized log"}, runErr: "benchmark execution failed", wantHTTP: http.StatusOK, wantAccessCheck: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := NewRunStore()
			snapshot := coordinator.Resources{CPURequest: "250m", CPULimit: "1", MemoryRequest: "128Mi", MemoryLimit: "512Mi"}
			if test.exists {
				affinity := testNodeAffinity()
				run, err := store.Create(context.Background(), "run-123", Target{K8sCluster: "local", Namespace: "databases", Instance: "postgres-1"}, RunSnapshot{Database: "app"}, snapshot, affinity)
				if err != nil {
					t.Fatal(err)
				}
				if test.status == RunStatusSucceeded || test.status == RunStatusFailed {
					if err := store.Complete(context.Background(), run.ID, test.status, test.result, test.runErr); err != nil {
						t.Fatal(err)
					}
				}
			}

			credentialLookupCalled := false
			accessCheckCalled := false
			api := newTestAPI(func(_ context.Context, token, cluster, namespace, instance string) (*everest.Credentials, error) {
				credentialLookupCalled = true
				return testCredentials(), nil
			}, func(_ context.Context, token, cluster, namespace, instance string) error {
				accessCheckCalled = true
				if token != "test-token" || cluster != "local" || namespace != "databases" || instance != "postgres-1" {
					t.Fatalf("unexpected instance access check arguments: token=%q target=%q/%q/%q", token, cluster, namespace, instance)
				}
				return test.accessErr
			}, testRunner{}, store, context.Background(), coordinator.Resources{})
			if test.omitAccessCheck {
				api.checkInstanceAccess = nil
			}

			r := httptest.NewRequest(http.MethodGet, "/api/runs/run-123", nil)
			r.SetPathValue("id", "run-123")
			if test.authorization != "" {
				r.Header.Set("Authorization", test.authorization)
			}
			w := httptest.NewRecorder()
			var logOutput bytes.Buffer
			previousLogOutput := log.Writer()
			log.SetOutput(&logOutput)
			defer log.SetOutput(previousLogOutput)
			api.getRun(w, r)
			if w.Code != test.wantHTTP {
				t.Fatalf("status=%d, want %d; body=%s", w.Code, test.wantHTTP, w.Body.String())
			}
			if credentialLookupCalled {
				t.Fatal("status retrieval must not fetch database credentials")
			}
			if accessCheckCalled != test.wantAccessCheck {
				t.Fatalf("instance access check called=%v, want %v", accessCheckCalled, test.wantAccessCheck)
			}
			if test.accessErr != nil {
				if !strings.Contains(logOutput.String(), `benchmark run "run-123" access check failed`) {
					t.Fatalf("access-check failure was not logged: %q", logOutput.String())
				}
				if strings.Contains(logOutput.String(), "test-token") || strings.Contains(logOutput.String(), "bench-password") {
					t.Fatal("access-check log exposed a token or database password")
				}
			}
			if test.omitAccessCheck && !strings.Contains(logOutput.String(), "instance access check is unavailable") {
				t.Fatalf("missing access-check dependency was not logged: %q", logOutput.String())
			}
			if test.wantHTTP != http.StatusOK {
				if strings.Contains(w.Body.String(), "nodeAffinity") {
					t.Fatal("unauthorized or unavailable status response exposed scheduling configuration")
				}
				if strings.Contains(w.Body.String(), "test-token") || strings.Contains(w.Body.String(), "bench-password") {
					t.Fatal("error response exposed sensitive data")
				}
				return
			}

			var response RunStatusResponse
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.ID != "run-123" || response.Status != test.status || response.Database != "app" || response.Resources != snapshot || response.CreatedAt.IsZero() {
				t.Fatalf("unexpected run status response: %+v", response)
			}
			if test.status == RunStatusRunning {
				if response.CompletedAt != nil || response.Output != "" {
					t.Fatalf("running response contains completion data: %+v", response)
				}
				return
			}
			if response.CompletedAt == nil || response.JobName != test.result.JobName || response.Output != test.result.Output || response.OutputTruncated != test.result.OutputTruncated || response.Error != test.runErr {
				t.Fatalf("result fields do not match stored run: %+v", response)
			}
			if strings.Contains(w.Body.String(), "bench-password") || strings.Contains(w.Body.String(), "test-token") {
				t.Fatal("run response exposed credentials or authorization token")
			}
		})
	}
}

func TestCreateRunPassesRunIDToCoordinator(t *testing.T) {
	var received string
	a := newTestAPI(func(context.Context, string, string, string, string) (*everest.Credentials, error) {
		return testCredentials(), nil
	}, nil, testRunnerFunc(func(_ context.Context, input coordinator.RunInput) (coordinator.Result, error) {
		received = input.RunID
		return coordinator.Result{}, nil
	}), NewRunStore(), context.Background(), coordinator.Resources{})
	run := awaitAcceptedRun(t, a, submitRun(a, modernRunBody))
	if received == "" || received != run.ID {
		t.Fatalf("coordinator received run ID %q, want stored ID %q", received, run.ID)
	}
}
