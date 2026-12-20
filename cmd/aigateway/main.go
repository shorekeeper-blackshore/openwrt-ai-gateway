package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"aigateway/internal/admin"
	"aigateway/internal/config"
	"aigateway/internal/gateway"
	"aigateway/internal/meter"
	"aigateway/internal/secret"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: aigateway serve|hash-password|set-password|issue-luci-ticket")
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "issue-luci-ticket":
		if os.Geteuid() != 0 {
			return errors.New("issue-luci-ticket must run as root")
		}
		fs := flag.NewFlagSet("issue-luci-ticket", flag.ContinueOnError)
		dir := fs.String("dir", "/etc/aigateway/luci-tickets", "private LuCI ticket directory")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("unexpected arguments")
		}
		ticket, err := admin.IssueLuCITicket(*dir)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(os.Stdout, ticket)
		return err
	case "hash-password", "set-password":
		fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
		path := fs.String("file", "/etc/aigateway/admin.hash", "management password hash path")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return errors.New("password must be provided on stdin")
		}
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 515))
		if err != nil {
			return err
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		hash, err := admin.HashPassword(password)
		if err != nil {
			return err
		}
		if args[0] == "hash-password" {
			_, err = fmt.Fprintln(os.Stdout, hash)
			return err
		}
		if err = os.MkdirAll(filepath.Dir(*path), 0700); err != nil {
			return err
		}
		return config.AtomicWrite(*path, []byte(hash+"\n"))
	default:
		return errors.New("usage: aigateway serve|hash-password|set-password|issue-luci-ticket")
	}
}

// Migrate historical labels before removing legacy key tombstones. Leaving the
// config alone if the ledger write fails keeps the migration retryable.
func pruneDeletedKeys(store *config.Store, ledger *meter.Ledger) error {
	names := make(map[string]string)
	for _, key := range store.Snapshot().Keys {
		if key.Deleted {
			names[key.ID] = key.Name
		}
	}
	if len(names) == 0 {
		return nil
	}
	if err := ledger.SeedKeyNames(names); err != nil {
		return err
	}
	return store.Update(func(data *config.Data) error {
		data.Keys = slices.DeleteFunc(data.Keys, func(key config.Key) bool { return key.Deleted })
		return nil
	})
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dir := fs.String("config-dir", "/etc/aigateway", "private configuration directory")
	apiAddr := fs.String("api-listen", "127.0.0.1:8317", "API listen address")
	adminAddr := fs.String("admin-listen", "127.0.0.1:8318", "admin listen address")
	timezone := fs.String("timezone", "Asia/Shanghai", "IANA timezone for usage totals")
	passwordFile := fs.String("admin-password-file", "", "password file, defaults to config-dir/admin.hash")
	certFile := fs.String("admin-cert", "", "optional admin HTTPS certificate")
	keyFile := fs.String("admin-key", "", "optional admin HTTPS key")
	logDays := fs.String("log-max-age-days", "", "override console log age limit in days (0 disables age pruning)")
	logBytes := fs.String("log-max-bytes", "", "override console log size limit (bytes, optional K/M/G suffix)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*certFile == "") != (*keyFile == "") {
		return errors.New("invalid arguments: optional TLS requires both --admin-cert and --admin-key")
	}
	if *passwordFile == "" {
		*passwordFile = filepath.Join(*dir, "admin.hash")
	}
	var overrides config.Retention
	var overrideErr error
	fs.Visit(func(f *flag.Flag) {
		if overrideErr != nil {
			return
		}
		switch f.Name {
		case "log-max-age-days":
			overrides.AgeManaged = true
			overrides.MaxAgeDays, overrideErr = config.ParseRetentionDays(*logDays)
		case "log-max-bytes":
			overrides.SizeManaged = true
			overrides.MaxBytes, overrideErr = config.ParseRetentionBytes(*logBytes)
		}
	})
	if overrideErr != nil {
		return overrideErr
	}
	loc, err := time.LoadLocation(*timezone)
	if err != nil {
		return err
	}
	store, err := config.Open(*dir)
	if err != nil {
		return err
	}
	if err := store.SetRetentionOverrides(overrides); err != nil {
		return err
	}
	ledger, err := meter.OpenLedger(filepath.Join(*dir, "usage.db"), loc)
	if err != nil {
		return err
	}
	defer ledger.Close()
	if err := pruneDeletedKeys(store, ledger); err != nil {
		return fmt.Errorf("migrate deleted keys: %w", err)
	}
	metrics := newMetrics(ledger, store)
	if err = metrics.SetRetention(store.Snapshot().Retention); err != nil {
		return err
	}
	vault, err := secret.Open(filepath.Join(*dir, "conversation-secrets"))
	if err != nil {
		return fmt.Errorf("open conversation secret vault: %w", err)
	}
	defer vault.Close()
	pruneSecrets := func() {
		keys := map[string]bool{}
		for _, k := range store.Snapshot().Keys {
			if !k.Deleted {
				keys[k.ID] = true
			}
		}
		if err := vault.Prune(keys); err != nil {
			log.Print("conversation secret cleanup failed")
		}
	}
	pruneSecrets()
	handler := gateway.New(store, metrics.record, metrics.reserveQuota)
	handler.SetSecretVault(vault)
	handler.SetRejectedRequestRecorder(metrics.recordRejectedRequest)
	circuitPath := filepath.Join(*dir, "circuit-history.json")
	if err := handler.LoadCircuitHistory(circuitPath); err != nil {
		log.Printf("load circuit history: %v", err)
	}
	api := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 7 * time.Minute, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10}
	managementHandler := admin.New(store, *passwordFile, loc, metrics, handler).(*admin.Server)
	managementHandler.SetSecretVault(vault)
	management := &http.Server{Handler: managementHandler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10}
	apiListener, err := net.Listen("tcp", *apiAddr)
	if err != nil {
		return fmt.Errorf("API listener: %w", err)
	}
	defer apiListener.Close()
	adminListener, err := net.Listen("tcp", *adminAddr)
	if err != nil {
		return fmt.Errorf("management listener: %w", err)
	}
	defer adminListener.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	saveCircuits := func() {
		if err := handler.SaveCircuitHistory(circuitPath); err != nil {
			log.Printf("save circuit history: %v", err)
		}
	}
	defer saveCircuits()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				saveCircuits()
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				pruneSecrets()
				if err := metrics.prune(); err != nil {
					log.Printf("retention: %v", err)
				}
			}
		}
	}()
	done := make(chan error, 2)
	go func() { done <- api.Serve(apiListener) }()
	go func() {
		if *certFile != "" {
			done <- management.ServeTLS(adminListener, *certFile, *keyFile)
			return
		}
		done <- management.Serve(adminListener)
	}()
	log.Printf("AI API listening on %s, management on %s", apiListener.Addr(), adminListener.Addr())
	select {
	case err = <-done:
		stop()
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go func() { _ = management.Shutdown(shutdown) }()
	if drainErr := api.Shutdown(shutdown); drainErr != nil {
		_ = api.Close()
	}
	_ = management.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
