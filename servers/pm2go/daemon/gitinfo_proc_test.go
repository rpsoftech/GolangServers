package daemon

import (
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// Starting an app in a repository shows its revision; a new commit plus a restart shows the new one.
func TestProcessInfoCarriesGitRevision(t *testing.T) {
	dir := newRepo(t)
	m := testManager(t)
	if _, err := m.Start(common.StartParams{Config: func() common.AppConfig { c := shell(t, "gitapp", "sleep 60"); c.Cwd = dir; return c }()}); err != nil {
		t.Fatal(err)
	}
	first := gitRun(t, dir, "rev-parse", "HEAD")
	deadline := time.Now().Add(20 * time.Second)
	wait := func(rev string) common.ProcessInfo {
		for time.Now().Before(deadline) {
			infos, _ := m.Describe("gitapp")
			if len(infos) > 0 && infos[0].Git != nil && infos[0].Git.Revision == rev {
				return infos[0]
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("revision %s never reported", rev)
		return common.ProcessInfo{}
	}
	if g := wait(first).Git; g.Branch != "main" {
		t.Fatalf("branch = %q", g.Branch)
	}
	commitFile(t, dir, "c.txt", "three", "third commit")
	second := gitRun(t, dir, "rev-parse", "HEAD")
	if _, err := m.Restart("gitapp"); err != nil {
		t.Fatal(err)
	}
	if g := wait(second).Git; g.Subject != "third commit" {
		t.Fatalf("subject = %q", g.Subject)
	}
}
