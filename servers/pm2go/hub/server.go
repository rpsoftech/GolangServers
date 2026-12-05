package hub

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// Run starts the hub. args are the flags after "hub".
func Run(args []string) error {
	if handled, err := RunBackupCommand(args, os.Stdout); handled { // "hub backup" and "hub restore", backup_cmd.go
		return err
	}
	if handled, err := RunSecretCommand(args, os.Stdout); handled { // "hub rotate-secret-key", secret_cmd.go
		return err
	}
	if handled, err := RunConfigCommand(args, os.Stdin, os.Stdout); handled { // "hub export" and "hub import", config_xfer_cmd.go
		return err
	}
	if len(args) > 0 && args[0] == "test-alert" {
		return runTestAlert(args[1:], os.Stdout)
	}
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	listen := fs.String("listen", "", "listen address (default from config, :8080)")
	proxy := fs.Bool("trust-proxy", false, "trust X-Forwarded-For/Proto from a reverse proxy (Caddy)")
	tlsCert := fs.String("tls-cert", "", "PEM certificate file for built-in TLS (reloaded when it changes or on SIGHUP)")
	tlsKey := fs.String("tls-key", "", "PEM private key file for built-in TLS")
	acmeDomain := fs.String("acme-domain", "", "obtain a Let's Encrypt certificate for this domain (needs port 80 and 443)")
	acmeHTTP := fs.String("acme-http", "", "plain HTTP listener that redirects to HTTPS and answers ACME HTTP-01 (default :80 with --acme-domain)")
	showKeys := fs.Bool("show-keys", false, "print the initial admin password and agent key, then exit")
	checkCfg := fs.Bool("check-config", false, "validate config.json, flags and stored settings, print every problem and exit 0 (ok) or 1 (problems) without starting")
	logFormat := fs.String("log-format", "", "log format: json (default) or text for development (env PMGO_LOG_FORMAT)")
	logLevel := fs.String("log-level", "", "log level: debug, info (default), warn or error (env PMGO_LOG_LEVEL)")
	resetAdmin := fs.Bool("reset-admin", false, "set a new random password for user admin (creates or re-enables it, ends its sessions), print it, then exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	home := Home()
	if *checkCfg {
		return runCheckConfig(home, checkFlagsFrom(*listen, *proxy, *tlsCert, *tlsKey, *acmeDomain, *acmeHTTP, *logLevel, *logFormat), os.Stdout)
	}
	if err := SetupLogging(*logFormat, *logLevel, os.Stderr); err != nil {
		return err
	}
	cfg, created, err := LoadConfig(home)
	if err != nil {
		return err
	}
	if *resetAdmin {
		store, err := OpenStore(home)
		if err != nil {
			return err
		}
		defer store.Close()
		pw := randHex(8)
		if err := store.ResetAdmin(pw); err != nil {
			return err
		}
		store.Audit(AuditEntry{User: "cli", IP: "local", Action: "user.password_reset", Target: "admin", Detail: "pm2go hub --reset-admin", Success: true})
		fmt.Printf("user admin has a new password (change required at next login): %s\n", pw)
		return nil
	}
	if *showKeys {
		store, err := OpenStore(home)
		if err != nil {
			return err
		}
		defer store.Close()
		if created { // nothing existed before: same as a first start
			return firstRunKeys(store, cfg, home)
		}
		fmt.Printf("initial admin password (user admin, must be changed at first login): %s\n", cfg.AdminPassword)
		if store.LegacyAgentKeyEnabled() {
			fmt.Printf("agent key: %s (legacy shared key, create per-host keys in the dashboard under Agent keys)\n", cfg.AgentKey)
		} else {
			fmt.Println("agent keys are stored hashed and shown once: create them in the dashboard under Agent keys")
		}
		fmt.Printf("config:    %s/config.json\n", home)
		return nil
	}
	trust := *proxy || os.Getenv("PMGO_TRUST_PROXY") == "1"
	cfg.TrustProxy = trust
	if *listen != "" {
		cfg.Listen = *listen
	}

	topts := TLSOptions{CertFile: cfg.TLSCert, KeyFile: cfg.TLSKey, ACMEDomain: cfg.ACMEDomain, ACMEHTTP: cfg.ACMEHTTP}
	if *tlsCert != "" {
		topts.CertFile = *tlsCert
	}
	if *tlsKey != "" {
		topts.KeyFile = *tlsKey
	}
	if *acmeDomain != "" {
		topts.ACMEDomain = *acmeDomain
	}
	if *acmeHTTP != "" {
		topts.ACMEHTTP = *acmeHTTP
	}
	if err := topts.Validate(); err != nil {
		return err
	}
	// fail fast: report every configuration problem at once instead of the first one a later step trips over
	if problems := CheckConfig(home, CheckFlags{TLS: topts, Listen: cfg.Listen, TrustProxy: trust, LogLevel: *logLevel, LogFormat: *logFormat}); len(problems) > 0 {
		return errors.New(strings.TrimSpace(formatProblems(problems)))
	}
	var tsetup *tlsSetup
	if topts.Enabled() {
		if tsetup, err = newTLSSetup(topts, home, cfg.Listen); err != nil {
			return err
		}
	}

	store, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer store.Close()
	if created {
		// New install: no shared key. Print a first per-host key (the smoke tests look for "agent key:").
		if err := firstRunKeys(store, cfg, home); err != nil {
			return err
		}
	}
	issues := NewIssues(store)
	reg := NewRegistry(store, issues)
	logs, err := OpenLogStore(home, LogOptions{RetentionDays: cfg.LogRetentionDays, MaxMB: cfg.LogMaxMB, RatePerSec: cfg.LogRatePerSec})
	if err != nil {
		return err
	}
	defer logs.Close()
	loadLogRetention(store, cfg, logs)
	reg.AttachLogStore(logs)
	notif := NewNotifier(store)
	notif.SetHubName(func() string { return LoadOpsSettings(store).EffectiveHubName() })
	engine, err := NewEngine(store, reg, notif)
	tgbot := NewTelegramBot(store, engine, notif, reg.Command) // inline buttons on Telegram alerts (telegram_bot.go)
	notif.buttons = tgbot
	if err != nil {
		return err
	}
	stop := make(chan struct{})
	// Make the dummy password hash now, in the background, so the first login with an
	// unknown name is not slower than the rest (it would show the name does not exist).
	go dummyHash()
	go issues.RunFlusher(stop)
	go reg.Trace.Run(stop)
	go reg.RunLatestRefresh(stop)               // newest pm2go version per channel, for the update chips and alerts
	go tgbot.Run(stop)                          // long-polls Telegram for button presses while enabled
	go reg.Rollouts().Run(stop)                 // staged update rollouts survive a restart: state is in the database
	go runEvaluate(engine, 2*time.Second, stop) // Engine.Run plus the pass duration for /metrics
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := store.Prune(time.Duration(cfg.RetentionDays) * 24 * time.Hour); err != nil {
					log.Print(err)
				}
			}
		}
	}()

	au, err := newAuth(cfg, store)
	if err != nil {
		return err
	}
	profiles, err := NewProfiles(store, home, cfg.ProfileMaxCount, cfg.ProfileMaxDays)
	if err != nil {
		return err
	}
	go profiles.RunPruner(stop)
	hb := NewHeartbeat(store, hubHealth(store, reg, engine, logs, time.Now))
	hb.Apply()
	defer hb.Stop()
	api := &API{cfg: cfg, auth: au, store: store, logdb: logs, reg: reg, engine: engine, notif: notif, profiles: profiles, ops: hb, tgbot: tgbot}
	defer holdHome(home)()                       // hub.pid, so "hub restore" refuses while this hub runs (restore.go)
	api.backup = startBackups(store, home, stop) // scheduled backups (backup_sched.go)
	handler := api.Handler()
	srv := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 3)
	var httpSrv *http.Server
	if tsetup != nil {
		srv.Handler, srv.TLSConfig = hsts(handler), tsetup.config
		httpSrv = tsetup.httpSrv
		go func() { errCh <- srv.ListenAndServeTLS("", "") }()
		if httpSrv != nil {
			go func() { errCh <- httpSrv.ListenAndServe() }()
		}
	} else {
		go func() { errCh <- srv.ListenAndServe() }()
	}
	msrv, err := api.startMetricsListener(errCh)
	if err != nil {
		return err
	}
	if msrv != nil {
		defer msrv.Close()
	}
	for _, w := range Warnings(topts, trust, cfg.Listen) {
		slog.Warn(w)
	}
	slog.Info("pm2go hub listening", "listen", cfg.Listen, "mode", Mode(topts, trust))

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
wait:
	for {
		select {
		case err := <-errCh:
			close(stop)
			return err
		case sig := <-sigs:
			if sig == syscall.SIGHUP {
				if tsetup != nil && tsetup.reload != nil {
					if err := tsetup.reload(); err != nil {
						log.Printf("pm2go hub: certificate reload failed, keeping the old one: %v", err)
					} else {
						log.Print("pm2go hub: TLS certificate reloaded")
					}
				}
				continue
			}
			break wait
		}
	}
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if httpSrv != nil {
		httpSrv.Shutdown(ctx)
	}
	if err := srv.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// firstRunKeys prints the first-start secrets: the initial admin password and
// one unbound agent key. The shared key from config.json stays unused (legacy
// switched off) on a new install.
func firstRunKeys(store *Store, cfg Config, home string) error {
	if err := store.SetLegacyAgentKeyEnabled(false); err != nil {
		return err
	}
	k, secret, err := store.CreateAgentKey("first-host", "", "install", 0, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	store.Audit(AuditEntry{User: "install", IP: "local", Action: "agentkey.create", Target: k.Name, Detail: fmt.Sprintf("id=%d first start", k.ID), Success: true})
	fmt.Printf("initial admin password (user admin, must be changed at first login): %s\nagent key: %s (name first-host, shown once; create more under Agent keys)\nconfig:    %s/config.json\n", cfg.AdminPassword, secret, home)
	return nil
}
