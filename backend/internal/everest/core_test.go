package everest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// setCoreURL points the client at url, as the chart would with
// openeverest.url, in a namespace core runs in.
func setCoreURL(t *testing.T, url string) {
	t.Helper()
	t.Setenv(URLEnv, url)
	t.Setenv(NamespaceEnv, "")
	t.Setenv(PodNamespaceEnv, "openeverest-system")
}

func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestLocateCore(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want CoreLocation
	}{
		{
			name: "both variables set",
			env: map[string]string{
				URLEnv:          "https://openeverest.example.com/",
				NamespaceEnv:    "everest-system",
				PodNamespaceEnv: "plugins",
			},
			want: CoreLocation{
				URL: "https://openeverest.example.com", URLFrom: URLEnv,
				Namespace: "everest-system", NamespaceFrom: NamespaceEnv,
			},
		},
		{
			name: "no URL: core's default Service in OPENEVEREST_NAMESPACE",
			env:  map[string]string{NamespaceEnv: "everest-system", PodNamespaceEnv: "plugins"},
			want: CoreLocation{
				URL:       "http://openeverest-server.everest-system.svc:8080",
				Namespace: "everest-system", NamespaceFrom: NamespaceEnv,
			},
		},
		{
			name: "no namespace: core runs beside the plugin",
			env:  map[string]string{URLEnv: "http://core:8080", PodNamespaceEnv: "openeverest-system"},
			want: CoreLocation{
				URL: "http://core:8080", URLFrom: URLEnv,
				Namespace: "openeverest-system", NamespaceFrom: PodNamespaceEnv,
			},
		},
		{
			name: "neither variable: the default Service in the pod's namespace",
			env:  map[string]string{PodNamespaceEnv: "openeverest-system"},
			want: CoreLocation{
				URL:       "http://openeverest-server.openeverest-system.svc:8080",
				Namespace: "openeverest-system", NamespaceFrom: PodNamespaceEnv,
			},
		},
		{
			name: "blank values are unset",
			env:  map[string]string{URLEnv: " ", NamespaceEnv: " ", PodNamespaceEnv: " openeverest-system "},
			want: CoreLocation{
				URL:       "http://openeverest-server.openeverest-system.svc:8080",
				Namespace: "openeverest-system", NamespaceFrom: PodNamespaceEnv,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LocateCore(envOf(tc.env))
			if err != nil {
				t.Fatalf("LocateCore: %v", err)
			}
			if got != tc.want {
				t.Errorf("LocateCore = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLocateCoreNoNamespace(t *testing.T) {
	// A URL alone is not enough: the namespace is part of the contract.
	for _, env := range []map[string]string{{}, {URLEnv: "http://core:8080"}} {
		_, err := LocateCore(envOf(env))
		if err == nil {
			t.Fatalf("LocateCore(%v): want an error", env)
		}
		for _, name := range []string{NamespaceEnv, "openeverest.namespace", PodNamespaceEnv} {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q does not name %s", err, name)
			}
		}
	}
}

func TestLocateCoreBadURL(t *testing.T) {
	for _, raw := range []string{"openeverest-server:8080", "ftp://core", "http://", "http://core/?a=b", "http://core/#x"} {
		_, err := LocateCore(envOf(map[string]string{URLEnv: raw, PodNamespaceEnv: "ns"}))
		if err == nil {
			t.Errorf("LocateCore(%s=%q): want an error", URLEnv, raw)
			continue
		}
		if !strings.Contains(err.Error(), "openeverest.url") {
			t.Errorf("error %q does not name openeverest.url", err)
		}
	}
}

func TestURLHint(t *testing.T) {
	def, _ := LocateCore(envOf(map[string]string{PodNamespaceEnv: "openeverest-system"}))
	if h := def.URLHint(); !strings.Contains(h, "the default for OpenEverest in namespace openeverest-system (from POD_NAMESPACE)") || !strings.Contains(h, "openeverest.url") {
		t.Errorf("default URLHint = %q", h)
	}
	set, _ := LocateCore(envOf(map[string]string{URLEnv: "http://core:8080", PodNamespaceEnv: "ns"}))
	if h := set.URLHint(); !strings.Contains(h, "http://core:8080 (from OPENEVEREST_URL)") {
		t.Errorf("URLHint = %q", h)
	}
}

func TestRequestsNeedACoreLocation(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(NamespaceEnv, "")
	t.Setenv(PodNamespaceEnv, "")
	err := CheckInstanceAccess(context.Background(), "token", "main", "db", "pg")
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || !strings.Contains(err.Error(), NamespaceEnv) {
		t.Fatalf("CheckInstanceAccess() error = %v, want a RequestError naming %s", err, NamespaceEnv)
	}
}

func TestUnreachableCoreErrorSaysWhatToSet(t *testing.T) {
	original := everestHTTPClient
	t.Cleanup(func() { everestHTTPClient = original })
	everestHTTPClient = &http.Client{Transport: roundTripper{handler: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}}}
	t.Setenv(URLEnv, "")
	t.Setenv(NamespaceEnv, "")
	t.Setenv(PodNamespaceEnv, "openeverest-system")

	err := CheckInstanceAccess(context.Background(), "token", "main", "db", "pg")
	if err == nil || !strings.Contains(err.Error(), "http://openeverest-server.openeverest-system.svc:8080") || !strings.Contains(err.Error(), "openeverest.url") {
		t.Fatalf("CheckInstanceAccess() error = %v, want the URL hint", err)
	}
}
