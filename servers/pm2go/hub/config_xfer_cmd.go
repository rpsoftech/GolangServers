package hub

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// RunConfigCommand handles "pm2go hub export" and "pm2go hub import". It returns
// handled=false for any other arguments. Both work on the hub home on this
// machine (like backup and restore). Import changes the database file, so it
// refuses to apply while a hub runs there: a dry run is always allowed, and the
// dashboard imports into a running hub.
func RunConfigCommand(args []string, in io.Reader, out io.Writer) (handled bool, err error) {
	if len(args) == 0 || (args[0] != "export" && args[0] != "import") {
		return false, nil
	}
	fs := flag.NewFlagSet("hub "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	passFile := fs.String("passphrase-file", "", "file with the passphrase that seals (export) or opens (import) the secrets")
	if args[0] == "export" {
		dest := fs.String("out", "", "write the file here (default: standard output)")
		format := fs.String("format", "", "json or yaml (default: from the extension of --out, else json)")
		withSecrets := fs.Bool("include-secrets", false, "put the secrets into the file, sealed with the passphrase from --passphrase-file")
		pos, err := splitArgs(fs, args[1:])
		if err != nil {
			return true, err
		}
		if len(pos) > 0 {
			return true, fmt.Errorf("unexpected argument %q", pos[0])
		}
		return true, cmdConfigExport(Home(), *dest, *format, *withSecrets, *passFile, out)
	}
	mode := fs.String("mode", modeMerge, "merge (add and update) or replace (also remove what the file does not list)")
	dry := fs.Bool("dry-run", false, "show what would change and stop")
	ask := fs.Bool("ask", false, "ask for secrets the file does not hold (typed text is visible)")
	secretsFile := fs.String("secrets-file", "", "file with lines KEY=VALUE for secrets the file does not hold")
	var secrets multiFlag
	fs.Var(&secrets, "secret", "KEY=VALUE for one secret the file does not hold (repeatable; keys are listed by a dry run)")
	pos, err := splitArgs(fs, args[1:])
	if err != nil {
		return true, err
	}
	if len(pos) != 1 {
		return true, fmt.Errorf("usage: pm2go hub import FILE [--dry-run] [--mode merge|replace] [--passphrase-file F] [--secret KEY=VALUE] [--secrets-file F] [--ask]")
	}
	return true, cmdConfigImport(Home(), pos[0], configImportArgs{mode: *mode, dry: *dry, ask: *ask, passFile: *passFile, secretsFile: *secretsFile, secrets: secrets}, in, out)
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }

func readSmallFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

func cmdConfigExport(home, dest, format string, withSecrets bool, passFile string, out io.Writer) error {
	pass := ""
	if withSecrets {
		if passFile == "" {
			return fmt.Errorf("--include-secrets needs --passphrase-file")
		}
		p, err := readSmallFile(passFile)
		if err != nil {
			return err
		}
		pass = p
	}
	if d := strings.ToLower(dest); format == "" && (strings.HasSuffix(d, ".yaml") || strings.HasSuffix(d, ".yml")) {
		format = "yaml"
	}
	st, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	doc, err := newConfigXfer(st, nil, nil, nil).Export(ExportOptions{Passphrase: pass})
	if err != nil {
		return err
	}
	b, err := doc.Marshal(format)
	if err != nil {
		return err
	}
	if dest == "" {
		_, err = out.Write(b)
		return err
	}
	if err := os.WriteFile(dest, b, 0o600); err != nil {
		return err
	}
	note := "secrets are placeholders: the import asks for them again"
	if doc.Sealed != nil {
		note = "secrets are sealed with your passphrase: keep the passphrase apart from the file"
	}
	fmt.Fprintf(out, "wrote %s (%d rules, %d channels, %d silences, %d labels); %s\n", dest, len(doc.Rules), len(doc.Channels), len(doc.Silences), len(doc.Labels), note)
	return nil
}

type configImportArgs struct {
	mode, passFile, secretsFile string
	dry, ask                    bool
	secrets                     []string
}

func parseSecretPairs(lines []string) (map[string]string, error) {
	m := map[string]string{}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("bad secret %q: use KEY=VALUE", strings.SplitN(l, "=", 2)[0])
		}
		m[strings.TrimSpace(k)] = v
	}
	return m, nil
}

func cmdConfigImport(home, file string, a configImportArgs, in io.Reader, out io.Writer) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	o := ImportOptions{Mode: a.mode, DryRun: a.dry}
	if a.passFile != "" {
		if o.Passphrase, err = readSmallFile(a.passFile); err != nil {
			return err
		}
	}
	lines := append([]string(nil), a.secrets...)
	if a.secretsFile != "" {
		b, err := os.ReadFile(a.secretsFile)
		if err != nil {
			return err
		}
		lines = append(lines, strings.Split(string(b), "\n")...)
	}
	if o.Secrets, err = parseSecretPairs(lines); err != nil {
		return err
	}
	if !a.dry {
		if err := HubRunning(home); err != nil {
			return fmt.Errorf("%w (use --dry-run to look, or import from the dashboard into a running hub)", err)
		}
	}
	st, err := OpenStore(home)
	if err != nil {
		return err
	}
	defer st.Close()
	x := newConfigXfer(st, nil, nil, nil)
	// Dry run first, so a prompt for the missing secrets is only shown once and nothing is half applied.
	plan := x.Import(data, ImportOptions{Mode: o.Mode, Passphrase: o.Passphrase, Secrets: o.Secrets, DryRun: true})
	if a.ask && len(plan.Missing) > 0 {
		r := bufio.NewReader(in)
		for _, k := range plan.Missing {
			fmt.Fprintf(out, "secret %s: ", k)
			v, _ := r.ReadString('\n')
			if v = strings.TrimRight(v, "\r\n"); v != "" {
				o.Secrets[k] = v
			}
		}
		plan = x.Import(data, ImportOptions{Mode: o.Mode, Passphrase: o.Passphrase, Secrets: o.Secrets, DryRun: true})
	}
	printPlan(out, plan)
	if len(plan.Errors) > 0 {
		return fmt.Errorf("%d problem(s) in the file: nothing was changed", len(plan.Errors))
	}
	if a.dry {
		fmt.Fprintln(out, "dry run: nothing was changed")
		return nil
	}
	plan = x.Import(data, o)
	if len(plan.Errors) > 0 {
		printPlan(out, plan)
		return fmt.Errorf("import failed: nothing was changed")
	}
	st.Audit(AuditEntry{User: "cli", Action: "config.import", Target: plan.Mode, Detail: plan.summary(), Success: true})
	fmt.Fprintln(out, "applied in one transaction")
	return nil
}

// printPlan writes the diff and the problems in a form a person can read.
func printPlan(out io.Writer, p *ImportPlan) {
	for _, c := range p.Changes {
		sym := map[string]string{"add": "+", "update": "~", "remove": "-"}[c.Action]
		line := fmt.Sprintf("%s %s %s", sym, c.Section, c.Key)
		if len(c.Fields) > 0 {
			line += " (" + strings.Join(c.Fields, ", ") + ")"
		}
		fmt.Fprintln(out, line)
	}
	for _, w := range p.Warnings {
		fmt.Fprintln(out, "warning:", w.String())
	}
	for _, e := range p.Errors {
		fmt.Fprintln(out, "error:", e.String())
	}
	if len(p.Missing) > 0 {
		fmt.Fprintln(out, "missing secrets (give them with --secret KEY=VALUE, --secrets-file or --ask):")
		for _, k := range p.Missing {
			fmt.Fprintln(out, "  "+k)
		}
	}
	if len(p.Changes) == 0 && len(p.Errors) == 0 {
		fmt.Fprintln(out, "no changes: this hub already matches the file")
	}
}
