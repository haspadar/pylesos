package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "diagnose" {
		if err := diagnoseCommand(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			if err == flag.ErrHelp {
				return
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "serve" {
		if err := serveCommand(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 3 || os.Args[1] != "fetch" {
		fmt.Fprintln(os.Stderr, "Использование: hobot fetch <url>, hobot serve или hobot diagnose --help")
		os.Exit(1)
	}

	client := http.Client{Timeout: 10 * time.Second}
	response, err := client.Get(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка запроса:", err)
		os.Exit(1)
	}

	_, copyErr := io.Copy(os.Stdout, response.Body)
	closeErr := response.Body.Close()
	if copyErr != nil {
		fmt.Fprintln(os.Stderr, "Ошибка вывода тела:", copyErr)
	}
	if closeErr != nil {
		fmt.Fprintln(os.Stderr, "Ошибка закрытия тела:", closeErr)
	}
	if copyErr != nil || closeErr != nil {
		os.Exit(1)
	}
}

func serveCommand(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	proxyFile := flags.String("proxy-config", "", "путь к JSON-конфигу прокси")
	browserConcurrency := flags.Int("browser-concurrency", 1, "максимум одновременных заданий Chromium")
	maxConcurrency := flags.Int("max-concurrency", 0, "максимум одновременных операций (0 — без общего лимита)")
	address := flags.String("addr", "127.0.0.1:3030", "адрес HTTP-сервиса")
	allowWildcard := flags.Bool("allow-wildcard", false, "разрешить привязку ко всем интерфейсам")
	hostConcurrency := flags.Int("host-concurrency", defaultHostConcurrency, "максимум параллельных операций на исходный хост")
	plainBase64Limit := flags.Int("plain-base64-limit", defaultPlainBase64Limit, "максимум исходных байтов последнего ответа plain/base64")
	headed := flags.Bool("headed", false, "показывать окно Chromium для локальной отладки")
	solverURL := flags.String("flare-solverr", "", "адрес решателя Cloudflare (пусто — выключено)")
	solverTimeout := flags.Duration("flare-solverr-timeout", 60*time.Second, "сколько решателю даётся на одну попытку")
	solverAttempts := flags.Int("flare-solverr-attempts", 3, "сколько попыток решения подряд")
	solverBackoff := flags.Duration("flare-solverr-backoff", 500*time.Millisecond, "пауза между попытками решения")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("лишние аргументы команды serve")
	}
	if *hostConcurrency < 1 {
		return fmt.Errorf("host-concurrency must be a positive integer")
	}
	if *plainBase64Limit < 1 || int64(*plainBase64Limit) == int64(^uint64(0)>>1) {
		return fmt.Errorf("plain-base64-limit must be a positive integer below MaxInt64")
	}
	if *solverAttempts < 1 || *solverAttempts > 10 {
		return fmt.Errorf("flare-solverr-attempts must be 1..10")
	}
	if *solverTimeout < time.Millisecond {
		return fmt.Errorf("flare-solverr-timeout must be at least 1ms")
	}
	if *solverBackoff < 0 {
		return fmt.Errorf("flare-solverr-backoff must not be negative")
	}
	config, err := loadProxyConfig(*proxyFile)
	if err != nil {
		return err
	}
	flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "browser-concurrency":
			config.BrowserConcurrency = browserConcurrency
		case "max-concurrency":
			config.MaxConcurrency = *maxConcurrency
		}
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	solver := solverConfig{baseURL: *solverURL, timeout: *solverTimeout, attempts: *solverAttempts, backoff: *solverBackoff}
	return serve(ctx, *address, solver, *headed, *allowWildcard, *hostConcurrency, *plainBase64Limit, config)
}
