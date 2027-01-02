package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ojoti/mianyuDocker/internal/model"
)

func (e containerExec) terminal(parent context.Context) (*model.ToolResult, error) {
	relay, ok := parent.Value(terminalKey{}).(exchangeFunc)
	if !ok || e.user == "" || strings.Split(e.user, ":")[0] == "0" {
		return nil, ErrTerminalDisabled
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	defer cancel()
	var session struct{ ID string }
	start := map[string]any{"Cmd": []string{"timeout", "-s", "KILL", "300", "/bin/sh", "-i"}, "Env": []string{"TERM=xterm-256color"},
		"User": e.user, "WorkingDir": e.root, "Tty": true, "AttachStdin": true, "AttachStdout": true, "AttachStderr": true, "Privileged": false}
	if err := e.c.doJSON(ctx, "POST", "/containers/"+url.PathEscape(e.id)+"/exec", start, &session); err != nil {
		return nil, err
	}
	if session.ID == "" {
		return nil, errors.New("missing terminal id")
	}
	base := "/exec/" + url.PathEscape(session.ID)
	minor := e.c.apiMinor.Load()
	if minor == 0 {
		minor = 44
	}
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("%s/v1.%d%s/start", e.c.baseURL, minor, base), strings.NewReader(`{"Detach":false,"Tty":true}`))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")
	res, err := e.c.httpClient.Transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	conn, ok := res.Body.(io.ReadWriteCloser)
	if !ok || res.StatusCode != http.StatusSwitchingProtocols {
		return nil, errors.New("terminal unavailable")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	output := make(chan []byte, 2)
	go func() {
		defer close(output)
		for {
			buf := make([]byte, 16384)
			n, err := conn.Read(buf)
			if n > 0 {
				select {
				case output <- buf[:n]:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	poll := time.NewTicker(125 * time.Millisecond)
	defer poll.Stop()
	for {
		var data []byte
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case data, ok = <-output:
			if !ok {
				return &model.ToolResult{}, nil
			}
		case <-poll.C:
		}
		frame, err := relay(data)
		if err != nil {
			return nil, err
		}
		if frame.Close {
			return &model.ToolResult{}, nil
		}
		if frame.Cols >= 10 && frame.Cols <= 400 && frame.Rows >= 2 && frame.Rows <= 160 {
			if err = e.c.doJSON(ctx, "POST", fmt.Sprintf("%s/resize?h=%d&w=%d", base, frame.Rows, frame.Cols), nil, nil); err != nil {
				return nil, err
			}
		}
		if len(frame.Data) > 0 {
			if _, err = conn.Write(frame.Data); err != nil {
				return nil, err
			}
		}
	}
}
