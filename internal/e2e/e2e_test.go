package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"frit/internal/client"
	"frit/internal/config"
	"frit/internal/protocol"
	"frit/internal/server"
	"frit/internal/web"
)

func TestMultiServerDynamicHalfCloseAndWebAPI(t *testing.T) {
	echoPort := startHalfCloseEcho(t)
	server1Port := freePort(t)
	server2Port := freePort(t)
	srv1InitialRemotePort := freePort(t)
	srv1DynamicRemotePort := freePort(t)
	srv2DynamicRemotePort := freePort(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv1 := server.New(config.Server{
		Listen: "tcp://127.0.0.1:" + strconv.Itoa(server1Port),
		PSK:    "e2e-secret-1",
		Host:   "127.0.0.1",
		Port:   server1Port,
	}, quietLogger())
	srv2 := server.New(config.Server{
		Listen: "tcp://127.0.0.1:" + strconv.Itoa(server2Port),
		PSK:    "e2e-secret-2",
		Host:   "127.0.0.1",
		Port:   server2Port,
	}, quietLogger())

	srv1Err := make(chan error, 1)
	srv2Err := make(chan error, 1)
	go func() { srv1Err <- srv1.Run(ctx) }()
	go func() { srv2Err <- srv2.Run(ctx) }()

	waitForDial(t, server1Port)
	waitForDial(t, server2Port)

	cfgPath := filepath.Join(t.TempDir(), "client.json")
	cli := client.New(config.Client{
		Path: cfgPath,
		Servers: []config.ClientServer{{
			ID:         "srv_init01",
			Server:     "tcp://127.0.0.1:" + strconv.Itoa(server1Port),
			PSK:        "e2e-secret-1",
			Enabled:    true,
			ServerHost: "127.0.0.1",
			ServerPort: server1Port,
			Tunnels: []protocol.TunnelSpec{{
				ID:         "tun_init01",
				LocalIP:    "127.0.0.1",
				LocalPort:  echoPort,
				RemoteIP:   "127.0.0.1",
				RemotePort: srv1InitialRemotePort,
				Enabled:    true,
			}},
		}},
	}, quietLogger())
	clientErr := make(chan error, 1)
	go func() { clientErr <- cli.Run(ctx) }()

	// 1. Wait for initial tunnel on server 1 and verify large payload (>100KB) + TCP half-close.
	bigPayload := make([]byte, 128*1024+777)
	_, _ = rand.Read(bigPayload)
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := tryHalfCloseEcho(srv1InitialRemotePort, bigPayload)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("initial tunnel never came up: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 2. Test Client Web API with JWT auth.
	cliWeb := httptest.NewServer(web.NewForClient(config.Web{
		Listen:   "127.0.0.1:0",
		Username: "admin",
		Password: "secret",
	}, cli, quietLogger()).Handler())
	defer cliWeb.Close()

	resp, err := http.Get(cliWeb.URL + "/api/client/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}

	cliToken := loginJWT(t, cliWeb.URL, "admin", "secret")

	// Dynamically add a second tunnel to server 1.
	addTun1 := map[string]any{
		"localIP":    "127.0.0.1",
		"localPort":  echoPort,
		"remoteIP":   "127.0.0.1",
		"remotePort": srv1DynamicRemotePort,
	}
	var created1 client.TunnelView
	doAuthJSON(t, http.MethodPost, cliWeb.URL+"/api/client/servers/srv_init01/tunnels", cliToken, addTun1, http.StatusCreated, &created1)
	if created1.Status != "listening" {
		t.Fatalf("expected dynamic tunnel listening on srv1, got %+v", created1)
	}
	if err := tryHalfCloseEcho(srv1DynamicRemotePort, []byte("srv1 dynamic tunnel works")); err != nil {
		t.Fatalf("srv1 dynamic tunnel echo failed: %v", err)
	}

	// 3. Dynamically add a SECOND server via POST /api/client/servers and add a tunnel to it!
	addSrv2 := map[string]any{
		"server":  "tcp://127.0.0.1:" + strconv.Itoa(server2Port),
		"psk":     "e2e-secret-2",
		"enabled": true,
	}
	var createdSrv2 client.ServerView
	doAuthJSON(t, http.MethodPost, cliWeb.URL+"/api/client/servers", cliToken, addSrv2, http.StatusCreated, &createdSrv2)

	// Wait for server 2 to connect.
	deadline = time.Now().Add(5 * time.Second)
	for {
		var snap client.StatusSnapshot
		doAuthJSON(t, http.MethodGet, cliWeb.URL+"/api/client/status", cliToken, nil, http.StatusOK, &snap)
		if snap.ConnectedServers == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("second server did not connect in time: %+v", snap)
		}
		time.Sleep(50 * time.Millisecond)
	}

	addTun2 := map[string]any{
		"localIP":    "127.0.0.1",
		"localPort":  echoPort,
		"remoteIP":   "127.0.0.1",
		"remotePort": srv2DynamicRemotePort,
	}
	var created2 client.TunnelView
	doAuthJSON(t, http.MethodPost, cliWeb.URL+"/api/client/servers/"+createdSrv2.ID+"/tunnels", cliToken, addTun2, http.StatusCreated, &created2)
	if created2.Status != "listening" {
		t.Fatalf("expected dynamic tunnel listening on srv2, got %+v", created2)
	}
	if err := tryHalfCloseEcho(srv2DynamicRemotePort, []byte("srv2 concurrent tunnel works")); err != nil {
		t.Fatalf("srv2 dynamic tunnel echo failed: %v", err)
	}

	// Verify config persistence saved both servers and their tunnels.
	loaded, err := config.LoadClient(cfgPath)
	if err != nil {
		t.Fatalf("reload persisted client config: %v", err)
	}
	if len(loaded.Servers) != 2 || len(loaded.Servers[0].Tunnels) != 2 || len(loaded.Servers[1].Tunnels) != 1 {
		t.Fatalf("unexpected persisted servers: %+v", loaded.Servers)
	}

	// 4. Delete the dynamic tunnel on server 1 and verify remote port closes.
	doAuthJSON(t, http.MethodDelete, cliWeb.URL+"/api/client/servers/srv_init01/tunnels/"+created1.ID, cliToken, nil, http.StatusOK, nil)
	if err := tryHalfCloseEcho(srv1DynamicRemotePort, []byte("should fail")); err == nil {
		t.Fatal("expected deleted tunnel port to be closed")
	}

	// 5. Remove server 2 dynamically and verify its remote port closes while server 1 keeps working.
	doAuthJSON(t, http.MethodDelete, cliWeb.URL+"/api/client/servers/"+createdSrv2.ID, cliToken, nil, http.StatusOK, nil)
	deadline = time.Now().Add(3 * time.Second)
	for {
		if err := tryHalfCloseEcho(srv2DynamicRemotePort, []byte("should fail")); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected removed server 2 remote port to close")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := tryHalfCloseEcho(srv1InitialRemotePort, []byte("srv1 still alive")); err != nil {
		t.Fatalf("srv1 stopped unexpectedly: %v", err)
	}

	cancel()
	for name, ch := range map[string]chan error{"srv1": srv1Err, "srv2": srv2Err, "client": clientErr} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("%s Run: %v", name, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not stop", name)
		}
	}
}

func TestClientFastShutdownWhenUnreachableAndSSEOpen(t *testing.T) {
	closedPort := freePort(t)
	webPort := freePort(t)
	webAddr := "127.0.0.1:" + strconv.Itoa(webPort)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cli := client.New(config.Client{
		Servers: []config.ClientServer{{
			ID:         "srv_dead01",
			Server:     "tcp://127.0.0.1:" + strconv.Itoa(closedPort),
			PSK:        "test-psk",
			Enabled:    true,
			ServerHost: "127.0.0.1",
			ServerPort: closedPort,
		}},
	}, quietLogger())
	webSrv := web.NewForClient(config.Web{
		Listen:   webAddr,
		Username: "admin",
		Password: "secret",
	}, cli, quietLogger())

	cliDone := make(chan error, 1)
	webDone := make(chan error, 1)
	go func() { cliDone <- cli.Run(ctx) }()
	go func() { webDone <- webSrv.Run(ctx) }()

	waitForDial(t, webPort)

	token := loginJWT(t, "http://"+webAddr, "admin", "secret")
	sseResp, err := http.Get("http://" + webAddr + "/api/events?token=" + token)
	if err != nil {
		t.Fatalf("open sse: %v", err)
	}
	defer sseResp.Body.Close()

	start := time.Now()
	cancel()

	select {
	case err := <-cliDone:
		if err != nil {
			t.Fatalf("client Run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("client did not stop promptly after cancel")
	}
	select {
	case err := <-webDone:
		if err != nil {
			t.Fatalf("web Run: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("web server did not stop promptly with active SSE")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("shutdown took too long: %v", elapsed)
	}
}

func loginJWT(t *testing.T, baseURL, user, pass string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	resp, err := http.Post(baseURL+"/api/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: %d", resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

func doAuthJSON(t *testing.T, method, url, token string, reqBody any, wantStatus int, out any) {
	t.Helper()
	var bodyReader io.Reader
	if reqBody != nil {
		b, _ := json.Marshal(reqBody)
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		t.Fatal(err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, url, resp.StatusCode, wantStatus, string(raw))
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

func tryHalfCloseEcho(port int, payload []byte) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(payload); err != nil {
		return err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	got, err := io.ReadAll(conn)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, payload) {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func startHalfCloseEcho(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				data, err := io.ReadAll(conn)
				if err != nil {
					return
				}
				_, _ = conn.Write(data)
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func waitForDial(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), time.Second)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server port %d not reachable: %v", port, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
