package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "init" {
		return provision(args[1:])
	}
	if len(args) == 0 || args[0] != "server" && args[0] != "client" {
		return fmt.Errorf("usage: flotilla init [options] | {server|client} -config FILE")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	file := flags.String("config", "config.json", "configuration file")
	check := flags.Bool("check", false, "validate configuration without opening TUN")
	if e := flags.Parse(args[1:]); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	server := args[0] == "server"
	c, tc, e := load(*file, server)
	if e != nil {
		return e
	}
	if *check {
		log.Print("configuration valid")
		return nil
	}
	tun, e := openTun(c.Device)
	if e != nil {
		return e
	}
	defer tun.Close()
	r := newRouter(c, server, tun)
	defer r.report()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 2)
	go func() { errs <- r.route() }()
	go func() {
		if server {
			errs <- r.serve(ctx, tc)
		} else {
			errs <- r.dial(ctx, tc)
		}
	}()
	e = <-errs
	cancel()
	tun.Close()
	<-errs
	return e
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e := run(ctx, os.Args[1:]); e != nil {
		log.Fatal(e)
	}
}
