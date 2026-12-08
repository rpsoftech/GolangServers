package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	chclient "github.com/jpillora/chisel/client"
	chshare "github.com/jpillora/chisel/share"
	"github.com/jpillora/chisel/share/cos"
	utility_functions "github.com/rpsoftech/golang-servers/utility/functions"
	"github.com/rpsoftech/golang-servers/validator"
)

type (
	Config struct {
		ServerIp           string         `json:"serverIp" validate:"required"`
		ServerPort         int            `json:"serverPort" validate:"required,port"`
		RemoteTunnelConfig []TunnelConfig `json:"remoteTunnelConfig" validate:"required,min=1"`
	}
	TunnelConfig struct {
		LocalPort  int `json:"localPort" validate:"required,port"`
		RemotePort int `json:"remotePort" validate:"required,port"`
	}
)

// restartDelay is the pause before a stopped chisel client is built again.
const restartDelay = 3 * time.Second

func main() {
	dir, err := currentDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	f, err := os.OpenFile(filepath.Join(dir, "debug.log"), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0666)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error opening log file: %v\n", err)
		os.Exit(1)
	}
	log.SetOutput(f)

	// Panics and errors must reach debug.log: the client usually runs without a console.
	code := 0
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("panic: %v", r)
				code = 1
			}
		}()
		if err := run(dir); err != nil {
			log.Printf("fatal: %v", err)
			code = 1
		}
	}()
	log.Print("Finished Function")
	f.Close()
	os.Exit(code)
}

func loadConfig(dir string) (*Config, error) {
	path := filepath.Join(dir, "configs.json")
	if exist, _ := utility_functions.Exist(path); !exist {
		return nil, fmt.Errorf("config not found at %s", path)
	}
	dat, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg := &Config{}
	if err := json.Unmarshal(dat, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if errs := validator.Validator.Validate(cfg); len(errs) > 0 {
		return nil, fmt.Errorf("invalid config: %#v", errs)
	}
	return cfg, nil
}

func newClient(cfg *Config) (*chclient.Client, error) {
	remote := make([]string, len(cfg.RemoteTunnelConfig))
	for i, r := range cfg.RemoteTunnelConfig {
		remote[i] = fmt.Sprintf("R:%d:%d", r.RemotePort, r.LocalPort)
	}
	return chclient.NewClient(&chclient.Config{
		Remotes:          remote,
		MaxRetryCount:    100,
		MaxRetryInterval: 60 * time.Minute,
		Server:           fmt.Sprintf("%s:%d", cfg.ServerIp, cfg.ServerPort),
	})
}

// run keeps a chisel client alive until the process is interrupted.
// A fresh client is built for every round, so a failed client is never reused.
func run(dir string) error {
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	chshare.BuildVersion = "1.9.1"
	ctx := cos.InterruptContext()

	for ctx.Err() == nil {
		if err := runOnce(ctx, cfg); err != nil {
			log.Printf("chisel: %v", err)
		}
		if !sleepCtx(ctx, restartDelay) {
			break
		}
	}
	log.Print("Interrupted, stopping")
	return nil
}

func runOnce(ctx context.Context, cfg *Config) error {
	client, err := newClient(cfg)
	if err != nil {
		return fmt.Errorf("new client: %w", err)
	}
	defer client.Close()

	log.Print("Chisel Started...!")
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	err = client.Wait()
	log.Print("Chisel Stopped...!")
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("wait: %w", err)
	}
	return nil
}

// sleepCtx waits d and returns true, or returns false early when ctx ends.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func isDebug() bool {
	return slices.Contains(os.Args, "--dev")
}

func currentDir() (string, error) {
	if isDebug() {
		return os.Getwd()
	}
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(exePath), nil
}
