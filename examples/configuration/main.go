// Run from the repository root; this example contacts only its own loopback fixture.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	binary := flag.String("hobot", "/tmp/hobot", "путь к собранному Hobot")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-time.After(250 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, "local defaults proof")
	}))
	defer fixture.Close()
	directory, err := os.MkdirTemp("", "hobot-config-example-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return err
	}
	config := "examples/configuration/override.json"
	command := exec.CommandContext(ctx, *binary, "serve", "--config", config, "--addr", address, "--timeout-ms=4000")
	var logs bytes.Buffer
	command.Stdout, command.Stderr = &logs, &logs
	if err := command.Start(); err != nil {
		return err
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	client := &http.Client{Timeout: 5 * time.Second}
	api := "http://" + address
	if err := waitReady(ctx, client, api); err != nil {
		return err
	}
	for _, tc := range []struct {
		name, extra string
		status      int
	}{
		{"Пропуск idle наследует лимит", "", 504},
		{"Явный idle=0 выключает лимит", `"idle_timeout_ms":0,`, 200},
	} {
		payload := fmt.Sprintf(`{%s"retry":false,"request":{"url":%q}}`, tc.extra, fixture.URL+"/slow")
		if err := post(client, api, payload, tc.status); err != nil {
			return err
		}
		fmt.Printf("%s: HTTP %d\n", tc.name, tc.status)
	}
	plan := fmt.Sprintf(`{"cases":[{"name":"local","transport":"plain","operation":{"idle_timeout_ms":0,"request":{"url":%q}},"check":{"status":200,"contains":"proof"}}]}`, fixture.URL+"/ready")
	planPath := filepath.Join(directory, "plan.json")
	if err := os.WriteFile(planPath, []byte(plan), 0600); err != nil {
		return err
	}
	operationPath := filepath.Join(directory, "operation.json")
	diagnostic := exec.CommandContext(ctx, *binary, "diagnose", "--config", config, "--timeout-ms=4000", "--plan", planPath, "--select", "local", "--output", operationPath, "--json")
	if output, err := diagnostic.CombinedOutput(); err != nil {
		return fmt.Errorf("diagnose: %w: %s", err, output)
	}
	operation, err := os.ReadFile(operationPath)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(operation, &fields); err != nil {
		return err
	}
	if string(fields["idle_timeout_ms"]) != "0" || string(fields["timeout_ms"]) != "4000" {
		return errors.New("экспорт потерял effective timeout или явный idle=0")
	}
	if err := post(client, api, string(operation), 200); err != nil {
		return err
	}
	fmt.Println("Экспорт diagnose сохраняет timeout=4000 и idle=0; serve возвращает HTTP 200")
	return nil
}
func waitReady(ctx context.Context, client *http.Client, api string) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(api)
		if err == nil {
			_ = response.Body.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return errors.New("локальный Hobot не запустился")
}
func post(client *http.Client, api, payload string, want int) error {
	response, err := client.Post(api+"/fetch", "application/json", bytes.NewBufferString(payload))
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("HTTP %d, ожидался %d: %s", response.StatusCode, want, body)
	}
	if want == 200 {
		var result struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			return err
		}
		if result.Status != 200 || result.Body != "local defaults proof" {
			return fmt.Errorf("неожиданный ответ fixture: %s", body)
		}
	}
	return nil
}
