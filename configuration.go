package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

//go:embed defaults.json
var bundledConfiguration []byte

// Shipped values are read-only; each command decodes its own independent copy.
func shippedConfiguration() configuration {
	var c configuration
	if err := json.Unmarshal(bundledConfiguration, &c); err != nil {
		panic("invalid bundled defaults.json")
	}
	return c
}

type configDuration struct{ time.Duration }

func (d *configDuration) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return errors.New("duration must be a string")
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return errors.New("invalid duration")
	}
	d.Duration = value
	return nil
}
func (d configDuration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

type configuration struct {
	Serve           serveConfiguration    `json:"serve"`
	RequestDefaults requestDefaults       `json:"request_defaults"`
	Diagnose        diagnoseConfiguration `json:"diagnose"`
	Fetch           fetchConfiguration    `json:"fetch"`
	Proxies         map[string]string     `json:"proxies"`
	Pools           map[string][]string   `json:"pools"`
}
type serveConfiguration struct {
	Addr               string         `json:"addr"`
	AllowWildcard      bool           `json:"allow_wildcard"`
	Headed             bool           `json:"headed"`
	BrowserConcurrency int            `json:"browser_concurrency"`
	MaxConcurrency     int            `json:"max_concurrency"`
	HostConcurrency    int            `json:"host_concurrency"`
	PlainBase64Limit   int            `json:"plain_base64_limit"`
	FlareSolverr       string         `json:"flare_solverr"`
	SolverTimeout      configDuration `json:"flare_solverr_timeout"`
	SolverAttempts     int            `json:"flare_solverr_attempts"`
	SolverBackoff      configDuration `json:"flare_solverr_backoff"`
}
type requestDefaults struct {
	TimeoutMS     int `json:"timeout_ms"`
	IdleTimeoutMS int `json:"idle_timeout_ms"`
}
type diagnoseConfiguration struct {
	Budget      configDuration `json:"budget"`
	MaxAttempts int            `json:"max_attempts"`
}
type fetchConfiguration struct {
	TimeoutMS int `json:"timeout_ms"`
}

func loadConfiguration(path string) (configuration, error) {
	c := shippedConfiguration()
	if path == "" {
		return c, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return c, errors.New("cannot open config")
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxInput+1))
	if err != nil || len(data) > maxInput {
		return c, errors.New("config must be at most 1 MiB")
	}
	if err := checkConfigObject(data); err != nil {
		return c, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return c, errors.New("invalid config fields or types")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return c, errors.New("config must contain one JSON object")
	}
	return c, nil
}

// Reject nulls and ambiguous duplicates before decoding a partial override.
func checkConfigObject(data []byte) error {
	fields, err := retryObjectFields(data)
	if err != nil {
		return errors.New("config requires objects without duplicate fields")
	}
	for _, value := range fields {
		value = bytes.TrimSpace(value)
		if bytes.Equal(value, []byte("null")) {
			return errors.New("config does not accept null")
		}
		if len(value) > 0 && value[0] == '{' {
			if err := checkConfigObject(value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c configuration) proxyConfig() proxyConfig {
	return proxyConfig{BrowserConcurrency: &c.Serve.BrowserConcurrency, MaxConcurrency: c.Serve.MaxConcurrency, Proxies: c.Proxies, Pools: c.Pools, requestDefaults: &c.RequestDefaults}
}
func (c configuration) validate() error {
	s := c.Serve
	if s.HostConcurrency < 1 {
		return errors.New("host-concurrency must be a positive integer")
	}
	if s.PlainBase64Limit < 1 || int64(s.PlainBase64Limit) == int64(^uint64(0)>>1) {
		return errors.New("plain-base64-limit must be a positive integer below MaxInt64")
	}
	if s.SolverAttempts < 1 || s.SolverAttempts > 10 {
		return errors.New("flare-solverr-attempts must be 1..10")
	}
	if s.SolverTimeout.Duration < time.Millisecond {
		return errors.New("flare-solverr-timeout must be at least 1ms")
	}
	if s.SolverBackoff.Duration < 0 {
		return errors.New("flare-solverr-backoff must not be negative")
	}
	if c.RequestDefaults.TimeoutMS < 1 || c.RequestDefaults.TimeoutMS > 300000 || c.RequestDefaults.IdleTimeoutMS < 0 || c.RequestDefaults.IdleTimeoutMS > 300000 {
		return errors.New("request_defaults requires timeout_ms 1..300000 and idle_timeout_ms 0..300000")
	}
	if c.Fetch.TimeoutMS < 1 || c.Fetch.TimeoutMS > 300000 {
		return errors.New("fetch timeout_ms must be 1..300000")
	}
	if c.Diagnose.Budget.Duration < time.Millisecond || c.Diagnose.Budget.Duration > 30*time.Minute || c.Diagnose.MaxAttempts < 1 || c.Diagnose.MaxAttempts > 16 {
		return errors.New("diagnose budget must be 1ms..30m, max_attempts 1..16")
	}
	_, err := c.proxyConfig().routes()
	return err
}

func addRequestFlags(flags *flag.FlagSet, c *configuration) {
	flags.IntVar(&c.RequestDefaults.TimeoutMS, "timeout-ms", c.RequestDefaults.TimeoutMS, "дефолт общего тайм-аута операции, мс")
	flags.IntVar(&c.RequestDefaults.IdleTimeoutMS, "idle-timeout-ms", c.RequestDefaults.IdleTimeoutMS, "дефолт plain idle тайм-аута, мс (0 — выключен)")
}

type configurationFlags struct {
	path, legacy string
	print        bool
}

func addConfigurationFlags(flags *flag.FlagSet) *configurationFlags {
	options := &configurationFlags{}
	flags.StringVar(&options.path, "config", "", "частичный JSON override штатной конфигурации")
	if flags.Name() != "fetch" {
		flags.StringVar(&options.legacy, "proxy-config", "", "прежний JSON прокси; несовместим с --config")
	}
	flags.BoolVar(&options.print, "print-config", false, "показать эффективную конфигурацию без endpoint и завершиться")
	return options
}
func parseConfiguration(flags *flag.FlagSet, args []string, c *configuration, options *configurationFlags) error {
	output := flags.Output()
	flags.SetOutput(io.Discard)
	err := flags.Parse(args)
	flags.SetOutput(output)
	if err != nil {
		return flags.Parse(args)
	}
	if options.path != "" && options.legacy != "" {
		return errors.New("use --config or --proxy-config, not both")
	}
	loaded, err := loadConfiguration(options.path)
	if err != nil {
		return err
	}
	if options.legacy != "" {
		legacy, err := loadProxyConfig(options.legacy)
		if err != nil {
			return err
		}
		loaded.Proxies, loaded.Pools = legacy.Proxies, legacy.Pools
		loaded.Serve.MaxConcurrency = legacy.MaxConcurrency
		if legacy.BrowserConcurrency != nil {
			loaded.Serve.BrowserConcurrency = *legacy.BrowserConcurrency
		}
	}
	if flags.Name() == "serve" {
		for name, target := range map[string]*int{"HOBOT_HOST_CONCURRENCY": &loaded.Serve.HostConcurrency, "HOBOT_PLAIN_BASE64_LIMIT": &loaded.Serve.PlainBase64Limit} {
			if raw := os.Getenv(name); raw != "" {
				value, err := strconv.Atoi(raw)
				if err != nil {
					return fmt.Errorf("%s must be an integer", name)
				}
				*target = value
			}
		}
	}
	*c = loaded
	if err := flags.Parse(args); err != nil {
		return err
	}
	return c.validate()
}
func printConfiguration(out io.Writer, c configuration) error {
	// Endpoints may contain credentials, query tokens or secrets in paths.
	if c.Serve.FlareSolverr != "" {
		c.Serve.FlareSolverr = "[configured]"
	}
	redacted := make(map[string]string, len(c.Proxies))
	for name := range c.Proxies {
		redacted[name] = "[configured]"
	}
	c.Proxies = redacted
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(c)
}
func (d requestDefaults) apply(o *Operation) {
	if o.TimeoutMS == 0 {
		o.TimeoutMS = d.TimeoutMS
	}
	if (o.Mode == "" || o.Mode == "plain") && !o.idleTimeoutSet && o.IdleTimeoutMS == 0 {
		o.IdleTimeoutMS = d.IdleTimeoutMS
	}
}

func addServeFlags(flags *flag.FlagSet, c *configuration) {
	s := &c.Serve
	flags.StringVar(&s.Addr, "addr", s.Addr, "адрес HTTP-сервиса")
	flags.BoolVar(&s.AllowWildcard, "allow-wildcard", s.AllowWildcard, "разрешить привязку ко всем интерфейсам")
	flags.BoolVar(&s.Headed, "headed", s.Headed, "показывать окно Chromium для локальной отладки")
	flags.IntVar(&s.BrowserConcurrency, "browser-concurrency", s.BrowserConcurrency, "максимум одновременных заданий Chromium")
	flags.IntVar(&s.MaxConcurrency, "max-concurrency", s.MaxConcurrency, "максимум одновременных операций (0 — без общего лимита)")
	flags.IntVar(&s.HostConcurrency, "host-concurrency", s.HostConcurrency, "максимум параллельных операций на исходный хост")
	flags.IntVar(&s.PlainBase64Limit, "plain-base64-limit", s.PlainBase64Limit, "максимум исходных байтов последнего ответа plain/base64")
	flags.StringVar(&s.FlareSolverr, "flare-solverr", s.FlareSolverr, "адрес решателя Cloudflare (пусто — выключено)")
	flags.DurationVar(&s.SolverTimeout.Duration, "flare-solverr-timeout", s.SolverTimeout.Duration, "сколько решателю даётся на одну попытку")
	flags.IntVar(&s.SolverAttempts, "flare-solverr-attempts", s.SolverAttempts, "сколько попыток решения подряд")
	flags.DurationVar(&s.SolverBackoff.Duration, "flare-solverr-backoff", s.SolverBackoff.Duration, "пауза между попытками решения")
	addRequestFlags(flags, c)
}

func configurationError(command string) error {
	return fmt.Errorf("лишние аргументы команды %s", command)
}
