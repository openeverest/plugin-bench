package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testAuthRequest = "*3\r\n$4\r\nAUTH\r\n$4\r\nuser\r\n$8\r\npassword\r\n"

type respExchange struct {
	request string
	reply   string
}

// serveRESP expects exact request bytes and closes the connection after the
// final exchange. An empty final reply simulates a server that closes mid-command.
func serveRESP(t *testing.T, exchanges ...respExchange) valkeyEndpoint {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- runRESPExchanges(listener, exchanges)
	}()
	t.Cleanup(func() {
		listener.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return valkeyEndpoint{address: listener.Addr().String(), user: "user", password: "password"}
}

func runRESPExchanges(listener *net.TCPListener, exchanges []respExchange) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	for i, exchange := range exchanges {
		request := make([]byte, len(exchange.request))
		if _, err := io.ReadFull(conn, request); err != nil {
			return fmt.Errorf("read RESP request %d: %w", i+1, err)
		}
		if string(request) != exchange.request {
			return fmt.Errorf("unexpected RESP request %d: got %q, want %q", i+1, request, exchange.request)
		}
		if exchange.reply != "" {
			if _, err := io.WriteString(conn, exchange.reply); err != nil {
				return fmt.Errorf("write RESP reply %d: %w", i+1, err)
			}
		}
	}
	return nil
}

func TestConnectAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name, reply, wantError string
	}{
		{name: "accepted", reply: "+OK\r\n"},
		{name: "rejected", reply: "-WRONGPASS password rejected\r\n", wantError: "Valkey authentication failed"},
		{name: "connection closed before reply", wantError: "Valkey connection failed during authentication"},
		{name: "incomplete reply", reply: "+OK", wantError: "Valkey connection failed during authentication"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := serveRESP(t, respExchange{testAuthRequest, tc.reply})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, reader, err := endpoint.connect(ctx)
			if conn != nil {
				defer conn.Close()
			}
			if tc.wantError == "" {
				if err != nil || conn == nil || reader == nil {
					t.Fatalf("expected an authenticated connection and reader, got error %v", err)
				}
				return
			}
			if err == nil || err.Error() != tc.wantError || conn != nil || reader != nil {
				t.Fatalf("expected %q without a connection or reader, got %v", tc.wantError, err)
			}
		})
	}
}

func TestConnectCanceledDuringAuthentication(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	endpoint := valkeyEndpoint{address: listener.Addr().String(), user: "user", password: "password"}
	serverDone := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverDone <- err
			return
		}
		defer conn.Close()
		err = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if err == nil {
			request := make([]byte, len(testAuthRequest))
			_, err = io.ReadFull(conn, request)
		}
		if err == nil {
			cancel()
			var extra [1]byte
			if _, readErr := conn.Read(extra[:]); readErr != io.EOF {
				err = fmt.Errorf("expected the canceled client to close its connection, got %v", readErr)
			}
		}
		serverDone <- err
	}()
	conn, _, err := endpoint.connect(ctx)
	if conn != nil {
		conn.Close()
	}
	listener.Close()
	if serverErr := <-serverDone; serverErr != nil {
		t.Fatal(serverErr)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
}

func TestVerifySeed(t *testing.T) {
	const prefix = "plugin-bench:test:"
	const keyCount = keyBatchSize + 1
	var firstBatch strings.Builder
	fmt.Fprintf(&firstBatch, "*%d\r\n$6\r\nEXISTS\r\n", keyBatchSize+1)
	for i := 1; i <= keyBatchSize; i++ {
		key := prefix + strconv.Itoa(i)
		fmt.Fprintf(&firstBatch, "$%d\r\n%s\r\n", len(key), key)
	}
	lastKey := prefix + strconv.Itoa(keyCount)
	lastRequest := fmt.Sprintf("*2\r\n$6\r\nEXISTS\r\n$%d\r\n%s\r\n", len(lastKey), lastKey)
	for _, tc := range []struct {
		name, reply string
		wantError   bool
	}{
		{name: "all keys present", reply: ":1\r\n"},
		{name: "partial key count", reply: ":0\r\n", wantError: true},
		{name: "connection closed", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := serveRESP(t,
				respExchange{testAuthRequest, "+OK\r\n"},
				respExchange{firstBatch.String(), fmt.Sprintf(":%d\r\n", keyBatchSize)},
				respExchange{lastRequest, tc.reply},
			)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := verifySeed(ctx, endpoint, prefix, keyCount)
			if tc.wantError {
				if err == nil || err.Error() != "Valkey did not confirm that all benchmark keys were seeded" {
					t.Fatalf("expected seed verification error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPreflightClusterTopology(t *testing.T) {
	const (
		infoRequest  = "*2\r\n$4\r\nINFO\r\n$7\r\ncluster\r\n"
		slotsRequest = "*2\r\n$7\r\nCLUSTER\r\n$5\r\nSLOTS\r\n"
		roleRequest  = "*1\r\n$4\r\nROLE\r\n"
		probeRequest = "*2\r\n$6\r\nEXISTS\r\n$24\r\nplugin-bench:{preflight}\r\n"
		moved        = "-MOVED 866 10.0.0.2:6379\r\n"
		nodeID       = "0123456789abcdef0123456789abcdef01234567"
		primaryRole  = "*3\r\n$6\r\nmaster\r\n:0\r\n*0\r\n"
		replicaRole  = "*5\r\n$5\r\nslave\r\n$8\r\n10.0.0.1\r\n:6379\r\n$9\r\nconnected\r\n:0\r\n"
	)
	info := func(enabled string) string {
		body := "# Cluster\r\ncluster_enabled:" + enabled
		return fmt.Sprintf("$%d\r\n%s\r\n", len(body), body)
	}
	node := "*3\r\n$8\r\n10.0.0.1\r\n:6379\r\n$40\r\n" + nodeID + "\r\n"
	slotRange := func(start, end int) string {
		return fmt.Sprintf("*3\r\n:%d\r\n:%d\r\n%s", start, end, node)
	}
	fullSlots := "*1\r\n" + slotRange(0, 16383)
	const (
		multipleShards = "Valkey cluster has more than one shard. Use a single-shard (replication) instance"
		unassigned     = "Valkey cluster does not have all hash slots assigned"
		unverified     = "could not verify Valkey cluster slots"
		notOwner       = "Valkey endpoint does not own the cluster hash slots. Use the primary that owns them"
	)
	auth := respExchange{testAuthRequest, "+OK\r\n"}
	for _, tc := range []struct {
		name      string
		exchanges []respExchange
		wantError string
	}{
		{name: "standalone primary", exchanges: []respExchange{auth, {infoRequest, info("0")}, {roleRequest, primaryRole}}},
		{name: "single shard primary", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots}, {probeRequest, ":0\r\n"}, {roleRequest, primaryRole}}},
		{name: "single shard primary with replica entry", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, "*1\r\n*4\r\n:0\r\n:16383\r\n" + node + node}, {probeRequest, ":1\r\n"}, {roleRequest, primaryRole}}},
		{name: "single shard replica", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots}, {probeRequest, moved}, {roleRequest, replicaRole}},
			wantError: "Valkey endpoint is a replica. Use the writable primary endpoint"},
		{name: "zero-slot primary", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, fullSlots}, {probeRequest, moved}, {roleRequest, primaryRole}}, wantError: notOwner},
		{name: "probe no permission", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots},
			{probeRequest, "-NOPERM No permissions to access a key\r\n"}},
			wantError: "Valkey benchmark user must have permission to run EXISTS on plugin-bench keys"},
		{name: "cluster down", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots},
			{probeRequest, "-CLUSTERDOWN The cluster is down\r\n"}}, wantError: unverified},
		{name: "probe ask redirect", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots},
			{probeRequest, "-ASK 866 10.0.0.2:6379\r\n"}}, wantError: unverified},
		{name: "truncated probe", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, fullSlots},
			{probeRequest, ":"}}, wantError: unverified},
		{name: "two shards", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, "*2\r\n" + slotRange(0, 8191) + slotRange(8192, 16383)}}, wantError: multipleShards},
		{name: "split ranges on one node", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, "*2\r\n" + slotRange(0, 5000) + slotRange(5001, 16383)}}, wantError: multipleShards},
		{name: "no slots", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, "*0\r\n"}}, wantError: unassigned},
		{name: "partial range", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, "*1\r\n" + slotRange(0, 100)}}, wantError: unassigned},
		{name: "no permission", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, "-NOPERM User has no permissions to run the 'cluster|slots' command\r\n"}},
			wantError: "Valkey benchmark user must have permission to run CLUSTER SLOTS"},
		{name: "oversized range count", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, "*99999\r\n"}}, wantError: unverified},
		{name: "oversized node field", exchanges: []respExchange{auth, {infoRequest, info("1")},
			{slotsRequest, "*1\r\n*3\r\n:0\r\n:16383\r\n*1\r\n$99999\r\n"}}, wantError: unverified},
		{name: "truncated reply", exchanges: []respExchange{auth, {infoRequest, info("1")}, {slotsRequest, "*1\r\n*3\r\n:0\r\n"}}, wantError: unverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := serveRESP(t, tc.exchanges...)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := endpoint.preflight(ctx)
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("expected preflight to pass, got %v", err)
				}
			} else if err == nil || err.Error() != tc.wantError {
				t.Fatalf("expected %q, got %v", tc.wantError, err)
			}
		})
	}
}
