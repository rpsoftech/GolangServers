package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// sampleEcosystemJSON is written by `pm2go ecosystem`. JSON has no comments,
// so the field explanations live in the YAML sample and in pm2go.md. It must
// load without warnings (TestEcosystemSamplesLoad).
const sampleEcosystemJSON = `{
  "apps": [
    {
      "name": "my-app",
      "script": "app.js",
      "args": ["--port", "8080"],
      "instances": 2,
      "namespace": "web",
      "env": {
        "NODE_ENV": "development"
      },
      "env_production": {
        "NODE_ENV": "production"
      },
      "autorestart": true,
      "max_restarts": 10,
      "min_uptime": 1000,
      "restart_delay": 500,
      "max_memory_restart": 512,
      "watch": false,
      "ignore_watch": ["node_modules", "*.log"],
      "cron_restart": "0 4 * * *",
      "wait_ready": true,
      "listen": ":8080",
      "listen_timeout": 8000
    }
  ]
}
`

// sampleEcosystemYAML is the same sample with comments.
const sampleEcosystemYAML = `# pm2go ecosystem file. Start every app with:  pm2go start ecosystem.yaml
# Start with the production environment:       pm2go start ecosystem.yaml --env-profile production
apps:
  - name: my-app              # unique name; instances share it
    script: app.js            # file or command; .js, .py and .sh get an interpreter
    args: ["--port", "8080"]  # arguments for the script
    instances: 2              # number of processes under this name
    namespace: web            # group name, usable as a target: pm2go restart web

    # Environment of the process. env_<profile> is merged over env when the
    # profile is selected with --env-profile.
    env:
      NODE_ENV: development
    env_production:
      NODE_ENV: production

    # Restart policy.
    autorestart: true         # restart after a crash
    max_restarts: 10          # consecutive unstable restarts before status errored
    min_uptime: 1000          # ms a run must last to count as stable
    restart_delay: 500        # ms between restarts
    max_memory_restart: 512   # restart above this many MB
    watch: false              # restart when files change
    ignore_watch: ["node_modules", "*.log"]
    cron_restart: "0 4 * * *" # restart on a cron schedule

    # Zero downtime reloads: all instances share one socket and the app tells
    # pm2go when it is ready (see the sdk/runtime package).
    wait_ready: true
    listen: ":8080"           # shared listening socket, or unix:/path
    listen_timeout: 8000      # ms to wait for the ready signal
`

// cmdEcosystem writes a sample ecosystem file into the current directory.
func cmdEcosystem(args []string) error {
	fs := flag.NewFlagSet("ecosystem", flag.ContinueOnError)
	yamlOut := fs.Bool("yaml", false, "write ecosystem.yaml (with comments) instead of ecosystem.json")
	force := fs.Bool("force", false, "overwrite an existing file")
	pos, _, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errors.New("ecosystem takes no arguments, only --yaml and --force")
	}
	name, body := "ecosystem.json", sampleEcosystemJSON
	if *yamlOut {
		name, body = "ecosystem.yaml", sampleEcosystemYAML
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if *force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(name, flags, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists (use --force to overwrite)", name)
		}
		return err
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("wrote %s\nedit it, then run: pm2go start %s\n", name, name)
	return nil
}
