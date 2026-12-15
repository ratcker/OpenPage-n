package main

import (
	"errors"
	"flag"
	"io"
	"time"
)

type cliConfig struct {
	interval time.Duration
	timeout  time.Duration
	once     bool
}

func parseCLI(args []string) (cliConfig, error) {
	flags := flag.NewFlagSet("source-watcher", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var config cliConfig
	flags.DurationVar(&config.interval, "interval", 30*time.Second, "time between checks")
	flags.DurationVar(&config.timeout, "timeout", 30*time.Second, "maximum time for each Git check")
	flags.BoolVar(&config.once, "once", false, "check every project once and exit")
	if err := flags.Parse(args); err != nil {
		return cliConfig{}, err
	}
	if config.interval <= 0 || config.timeout <= 0 || flags.NArg() != 0 {
		return cliConfig{}, errors.New("usage: source-watcher [-interval 30s] [-timeout 30s] [-once]")
	}
	return config, nil
}
