package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

func unhealthyProc(name, detail string) common.ProcessInfo {
	return common.ProcessInfo{Name: name, Status: common.StatusOnline, Health: common.HealthUnhealthy, HealthDetail: detail}
}

func TestUnhealthyRuleFiresAndResolves(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "health", Enabled: true, Level: "warning", Type: TypeProcUnhealthy, DurationS: 30, NotifyResolved: true}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5, unhealthyProc("api", "status 503"))
	e.eng.Evaluate()
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "pending" {
		t.Fatalf("want one pending alert, got %+v", a)
	}
	e.advance(20 * time.Second)
	if e.tg.count() != 0 {
		t.Fatal("notified before duration elapsed")
	}
	e.advance(11 * time.Second)
	if a := e.eng.Active(); len(a) != 1 || a[0].State != "firing" || !strings.Contains(a[0].Detail, "status 503") {
		t.Fatalf("want firing with the failure, got %+v", a)
	}
	e.tg.wait(t, 1)
	healthy := common.ProcessInfo{Name: "api", Status: common.StatusOnline, Health: common.HealthHealthy}
	e.setSnapshot("s1", 5, healthy)
	e.advance(time.Second)
	e.advance(11 * time.Second)
	if len(e.eng.Active()) != 0 {
		t.Fatalf("alert should be resolved: %+v", e.eng.Active())
	}
	msgs := e.tg.wait(t, 2)
	if !strings.Contains(msgs[1]["text"].(string), "RESOLVED") {
		t.Fatalf("no resolved message: %v", msgs[1])
	}
}

func TestUnknownAndNoCheckAreNotUnhealthy(t *testing.T) {
	e := setup(t)
	if _, err := e.eng.AddRule(Rule{Name: "health", Enabled: true, Level: "warning", Type: TypeProcUnhealthy}); err != nil {
		t.Fatal(err)
	}
	e.setSnapshot("s1", 5,
		common.ProcessInfo{Name: "a", Status: common.StatusOnline},
		common.ProcessInfo{Name: "b", Status: common.StatusOnline, Health: common.HealthUnknown})
	e.advance(time.Second)
	if a := e.eng.Active(); len(a) != 0 {
		t.Fatalf("no alert expected, got %+v", a)
	}
}
