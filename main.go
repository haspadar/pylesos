package main

import (
	"context"
	"errors"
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
	if len(os.Args) >= 2 && os.Args[1] == "fetch" {
		if err := fetchCommand(os.Args[2:], os.Stdout); err != nil && err != flag.ErrHelp {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	fmt.Fprintln(os.Stderr, "Использование: hobot fetch <url>, hobot serve или hobot diagnose --help")
	os.Exit(1)
}

func fetchCommand(args []string, out io.Writer) error {
	c := shippedConfiguration()
	flags := flag.NewFlagSet("fetch", flag.ContinueOnError)
	options := addConfigurationFlags(flags)
	flags.IntVar(&c.Fetch.TimeoutMS, "timeout-ms", c.Fetch.TimeoutMS, "тайм-аут прямого GET, мс")
	if err := parseConfiguration(flags, args, &c, options); err != nil {
		return err
	}
	if options.legacy != "" {
		return fmt.Errorf("fetch does not support --proxy-config")
	}
	if options.print {
		return printConfiguration(out, c)
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("использование: hobot fetch [параметры] <url>")
	}
	client := http.Client{Timeout: time.Duration(c.Fetch.TimeoutMS) * time.Millisecond}
	response, err := client.Get(flags.Arg(0))
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, response.Body)
	return errors.Join(copyErr, response.Body.Close())
}

func serveCommand(args []string) error {
	c := shippedConfiguration()
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	options := addConfigurationFlags(flags)
	addServeFlags(flags, &c)
	if err := parseConfiguration(flags, args, &c, options); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return configurationError("serve")
	}
	if options.print {
		return printConfiguration(os.Stdout, c)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := c.Serve
	solver := solverConfig{baseURL: s.FlareSolverr, timeout: s.SolverTimeout.Duration, attempts: s.SolverAttempts, backoff: s.SolverBackoff.Duration}
	return serve(ctx, s.Addr, solver, s.Headed, s.AllowWildcard, s.HostConcurrency, s.PlainBase64Limit, c.proxyConfig())
}
