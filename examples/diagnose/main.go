// Run from the repository root. This example contacts only its own loopback fixture.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	binary := flag.String("hobot", "/tmp/hobot", "путь к собранному Hobot")
	output := flag.String("output", "", "новый файл для выбранного plain Operation")
	flag.Parse()
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><main id="ready">stable fixture</main><script id="data" type="application/json">{"name":"fixture"}</script>`)
	}))
	defer fixture.Close()
	raw, err := os.ReadFile("examples/diagnose/plan.json")
	if err != nil {
		return err
	}
	var plan struct {
		HeaderSets json.RawMessage `json:"header_sets"`
		StepSets   json.RawMessage `json:"step_sets"`
		Cases      []struct {
			Name      string                     `json:"name"`
			Transport string                     `json:"transport"`
			HeaderSet string                     `json:"header_set,omitempty"`
			StepSet   string                     `json:"step_set,omitempty"`
			Operation map[string]json.RawMessage `json:"operation"`
			Check     json.RawMessage            `json:"check"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return err
	}
	for i := range plan.Cases {
		request, err := json.Marshal(map[string]string{"url": fixture.URL + "/page"})
		if err != nil {
			return err
		}
		plan.Cases[i].Operation["request"] = request
	}
	raw, err = json.Marshal(plan)
	if err != nil {
		return err
	}
	directory, err := os.MkdirTemp("", "hobot-diagnose-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(directory) }()
	path := filepath.Join(directory, "plan.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		return err
	}
	args := []string{"diagnose", "--plan", path, "--budget", "45s"}
	if *output != "" {
		args = append(args, "--select", "plain-html", "--output", *output)
	}
	command := exec.Command(*binary, args...)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return command.Run()
}
