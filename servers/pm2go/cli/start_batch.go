package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// loadCheckedEcosystem loads every app of the file and validates all of them
// before anything starts. Every problem is reported at once. Warnings go to
// stderr unless --strict makes them errors.
func loadCheckedEcosystem(o *startOpts, path string) ([]common.AppConfig, error) {
	chk := common.CheckEcosystem(path, o.profile, true)
	if err := chk.Err(o.strict); err != nil {
		printWarnings(os.Stderr, chk.Problems, o.strict, err)
		return nil, err
	}
	printWarnings(os.Stderr, chk.Problems, o.strict, nil)
	return chk.Apps, nil
}

// printWarnings prints the warnings that are not part of err already.
func printWarnings(w io.Writer, ps []common.Problem, strict bool, err error) {
	if strict {
		return // they are errors, printed with err
	}
	for _, p := range ps {
		if p.Warning {
			fmt.Fprintf(w, "warning: %s\n", p)
		}
	}
}

// checkSingle validates the app built from a command line with the same
// rules as an ecosystem file.
func checkSingle(o *startOpts, c common.AppConfig) error {
	ps := common.ValidateApps("", []common.AppConfig{c}, true)
	for _, p := range ps {
		if p.Warning && !o.strict {
			fmt.Fprintf(os.Stderr, "warning: %s\n", p)
		}
	}
	if b := common.Blocking(ps, o.strict); len(b) > 0 {
		return &common.ValidationError{Problems: b}
	}
	return nil
}

// runStart prints the plan (--dry-run) or starts the apps. A whole ecosystem
// file goes to the daemon as one batch that is applied all or nothing.
func runStart(o *startOpts, target string, cfgs []common.AppConfig) error {
	if o.dryRun {
		printStartPlan(os.Stdout, cfgs)
		return nil
	}
	if !common.IsEcosystemFile(target) {
		var infos []common.ProcessInfo
		if err := call(common.MethodStart, common.StartParams{Config: cfgs[0], CLIEnv: os.Environ()}, &infos); err != nil {
			return fmt.Errorf("%s: %w", cfgs[0].Name, err)
		}
		return listAfter(infos)
	}
	var infos []common.ProcessInfo
	if _, err := callWarn(common.MethodStartBatch, common.StartBatchParams{Configs: cfgs, CLIEnv: os.Environ()}, &infos); err != nil {
		return err
	}
	return listAfter(infos)
}

// printStartPlan lists what a start would create.
func printStartPlan(w io.Writer, cfgs []common.AppConfig) {
	fmt.Fprintf(w, "valid: would start %d app(s):\n", len(cfgs))
	for _, c := range cfgs {
		listen := c.Listen
		if listen == "" {
			listen = "-"
		}
		if c.IsMonitor() {
			fmt.Fprintf(w, "  %s  monitor-only (%s), pm2go never starts or stops it\n", c.Name, c.MonitorKind())
			continue
		}
		fmt.Fprintf(w, "  %s  script=%s  instances=%d  listen=%s\n", c.Name, c.Script, c.InstancesOrDefault(), listen)
	}
}

// callWarn is call, but also returns the warnings of the response.
func callWarn(method string, params any, out any) ([]string, error) {
	conn, err := connect(true)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	b, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(conn).Encode(common.Request{Method: method, Params: b}); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp common.Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return resp.Warnings, errors.New(resp.Error)
	}
	if out != nil && len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, out); err != nil {
			return resp.Warnings, err
		}
	}
	for _, w := range resp.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	return resp.Warnings, nil
}
