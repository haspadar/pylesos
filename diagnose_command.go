package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func diagnoseCommand(args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("diagnose", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "JSON с явным списком cases для одного разрешённого URL")
	proxyPath := flags.String("proxy-config", "", "конфигурация конкретных именованных proxy, без пулов в cases")
	budget := flags.Duration("budget", 60*time.Second, "общий бюджет, от 1ms до 30m")
	attempts := flags.Int("max-attempts", 8, "максимум случаев, 1..16; одна попытка на случай")
	jsonOutput := flags.Bool("json", false, "машиночитаемый отчёт без тел, cookies и URL query")
	curlEnabled := flags.Bool("enable-curl", false, "явно разрешить эталонный curl, если установлен")
	solver := flags.String("flare-solverr", "", "явный loopback endpoint FlareSolverr для контрольного стенда")
	control := flags.Bool("control-fixture", false, "подтвердить локальный контрольный стенд для решателя")
	selected := flags.String("select", "", "имя успешного случая для ручного экспорта Operation")
	output := flags.String("output", "", "новый файл Operation; требует --select")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Использование: hobot diagnose --plan plan.json [параметры]\nДля собственных или разрешённых источников; только GET/HEAD, без повторов\n401/403 или challenge останавливают весь план, включая другие маршруты\n200 требует явной проверки содержимого; конфигурация выбирается вручную\nURL query скрыт в отчёте; выбранный публичный URL сохраняется в сценарии\nНе помещайте секреты в URL, selectors или обычные headers; фильтр имён не распознаёт произвольные секреты")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *planPath == "" {
		return errors.New("укажите --plan; справка: hobot diagnose --help")
	}
	if *budget < time.Millisecond || *budget > 30*time.Minute || *attempts < 1 || *attempts > 16 {
		return errors.New("budget должен быть 1ms..30m, max-attempts 1..16")
	}
	if (*selected == "") != (*output == "") {
		return errors.New("--select и --output задаются вместе")
	}
	file, err := os.Open(*planPath)
	if err != nil {
		return errors.New("не удалось открыть план")
	}
	plan, err := readDiagnosticPlan(file)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	config, err := loadProxyConfig(*proxyPath)
	if err != nil {
		return errors.New("не удалось прочитать proxy-config")
	}
	routes, err := config.routes()
	if err != nil {
		return errors.New("некорректный proxy-config")
	}
	cases, err := plan.prepare(routes)
	if err != nil {
		return err
	}
	if err := diagnosticCapabilities(cases, *curlEnabled, *solver, *control); err != nil {
		return err
	}
	browser := newDiagnosticBrowserFetcher("")
	defer browser.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	run := diagnosticRun{routes: routes, browser: browser, solver: *solver, budget: *budget, attempts: *attempts}
	report := run.execute(ctx, cases)
	if err := writeDiagnosticReport(out, report, *jsonOutput); err != nil {
		return err
	}
	if *selected != "" {
		if err := exportDiagnostic(cases, report, *selected, *output); err != nil {
			return err
		}
	}
	for _, item := range report.Cases {
		if item.ClientStatus != "ok" || item.CheckStatus != "pass" {
			return errors.New("диагностика содержит неуспешные случаи; см. отчёт")
		}
	}
	if report.StopReason != "" {
		return errors.New("план выполнен частично; см. отчёт")
	}
	return nil
}
func diagnosticCapabilities(cases []diagnosticCase, curlEnabled bool, solver string, control bool) error {
	for _, c := range cases {
		if c.Transport == "curl" {
			if !curlEnabled {
				return errors.New("curl требует явного --enable-curl")
			}
			if _, err := exec.LookPath("curl"); err != nil {
				return errors.New("curl недоступен")
			}
			if c.Operation.IdleTimeoutMS != 0 {
				return errors.New("эталонный curl не поддерживает idle_timeout_ms")
			}
		}
		if c.Transport == "flaresolverr" && (!control || !diagnosticLoopback(solver) || !diagnosticLoopback(c.Operation.Request.URL)) {
			return errors.New("FlareSolverr требует --control-fixture и loopback URL источника и решателя")
		}
	}
	return nil
}
func diagnosticLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !validURL(raw) {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}
