package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

type terminalTransport func(*http.Request) (*http.Response, error)

func (f terminalTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTerminalPTY(t *testing.T) {
	client, err := New("http://docker", "", false)
	if err != nil {
		t.Fatal(err)
	}
	task := model.AgentTask{
		NodeID: "n", EnvironmentID: "env_test",
		Tool: &model.ToolRequest{NodeID: "n", EnvironmentID: "env_test", Kind: "PTY"},
	}
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	execs, resizes := 0, 0
	client.httpClient.Transport = terminalTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		ok := func(body string) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/v1.44") {
		case "GET /containers/mianyu-env-test/json":
			return ok(`{"Id":"one","Config":{"Labels":{"com.mianyu.managed":"true","com.mianyu.environment.id":"env_test"}},"State":{"Running":true}}`)
		case "POST /containers/one/exec":
			execs++
			var req struct {
				Cmd                                                      []string
				User, WorkingDir                                         string
				Tty, Privileged, AttachStdin, AttachStdout, AttachStderr bool
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Tty || !req.AttachStdin || !req.AttachStdout ||
				!req.AttachStderr || req.Privileged || req.User != "101:101" || req.WorkingDir != "/tmp" ||
				!slices.Equal(req.Cmd, []string{"timeout", "-s", "KILL", "300", "/bin/sh", "-i"}) {
				t.Fatalf("unexpected terminal options: %+v err=%v", req, err)
			}
			return ok(`{"Id":"tty"}`)
		case "POST /exec/tty/start":
			if r.Header.Get("Upgrade") != "tcp" || r.Header.Get("Connection") != "Upgrade" {
				t.Fatal("missing Docker connection upgrade")
			}
			return &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: local}, nil
		case "POST /exec/tty/resize":
			if r.URL.Query().Get("w") != "80" || r.URL.Query().Get("h") != "24" {
				t.Fatal("bad terminal size")
			}
			resizes++
			return ok("")
		}
		return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	t.Setenv("MIANYU_TERMINAL_ENABLED", "false")
	if _, err := client.RunTool(ctx, task); err != ErrTerminalDisabled {
		t.Fatal("disabled terminal not refused", err)
	}
	t.Setenv("MIANYU_TERMINAL_ENABLED", "true")
	if _, err := client.RunTool(ctx, task); err != ErrTerminalDisabled {
		t.Fatal("missing terminal relay not refused", err)
	}
	answered := false
	ctx = WithTerminal(ctx, func(data []byte) (model.TerminalFrame, error) {
		switch string(data) {
		case "":
			return model.TerminalFrame{}, nil
		case "prompt":
			return model.TerminalFrame{Data: []byte("pwd\n"), Rows: 24, Cols: 80}, nil
		case "answer":
			answered = true
			return model.TerminalFrame{Close: true}, nil
		default:
			return model.TerminalFrame{}, fmt.Errorf("unexpected output %q", data)
		}
	})
	task.Spec.RunAs = "0:0"
	if _, err := client.RunTool(ctx, task); err == nil || execs != 0 {
		t.Fatal("root session not refused")
	}
	task.Spec.RunAs = "101:101"
	done := make(chan error, 1)
	go func() {
		defer peer.Close()
		if _, err := io.WriteString(peer, "prompt"); err != nil {
			done <- err
			return
		}
		var input [4]byte
		if _, err := io.ReadFull(peer, input[:]); err != nil || string(input[:]) != "pwd\n" {
			done <- fmt.Errorf("unexpected input %q err=%v", input, err)
			return
		}
		_, err := io.WriteString(peer, "answer")
		done <- err
	}()
	result, err := client.RunTool(ctx, task)
	if err != nil || result == nil || !answered || resizes != 1 || execs != 1 {
		t.Fatalf("answered=%v resizes=%d execs=%d err=%v", answered, resizes, execs, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
