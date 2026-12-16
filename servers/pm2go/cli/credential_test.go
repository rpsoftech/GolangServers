package cli

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

const cliTestPassword = "Sup3r-Secret-pw!"

type credRig struct {
	env       credEnv
	out, errw bytes.Buffer
	stored    map[string]string
	typed     [][]byte
	removeHad bool
	verifyErr error
	storeErr  error
}

func newCredRig(tty bool, typed ...string) *credRig {
	r := &credRig{stored: map[string]string{}}
	for _, t := range typed {
		r.typed = append(r.typed, []byte(t))
	}
	r.env = credEnv{
		stdin: strings.NewReader(""), stdout: &r.out, stderr: &r.errw,
		isTTY: func() bool { return tty },
		readPass: func() ([]byte, error) {
			if len(r.typed) == 0 {
				return nil, errors.New("no more input")
			}
			b := r.typed[0]
			r.typed = r.typed[1:]
			return b, nil
		},
		store: func(a string, pw []byte) error {
			if r.storeErr != nil {
				return r.storeErr
			}
			r.stored[a] = string(pw)
			return nil
		},
		list:   func() ([]string, error) { return []string{`.\a`, `CORP\b`}, nil },
		verify: func(string) error { return r.verifyErr },
		remove: func(string) (bool, error) { return r.removeHad, nil },
	}
	return r
}

func TestCredentialSetAsksTwiceAndNeverPrintsThePassword(t *testing.T) {
	r := newCredRig(true, cliTestPassword, cliTestPassword)
	if err := runCredential([]string{"set", `.\svcapp`}, r.env); err != nil {
		t.Fatal(err)
	}
	if r.stored[`.\svcapp`] != cliTestPassword {
		t.Fatalf("stored %q", r.stored)
	}
	if strings.Contains(r.out.String()+r.errw.String(), cliTestPassword) {
		t.Fatal("the password was printed")
	}
	if !strings.Contains(r.out.String(), `.\svcapp`) {
		t.Fatalf("output %q", r.out.String())
	}
}

func TestCredentialSetRefusals(t *testing.T) {
	r := newCredRig(true, "one", "two")
	if err := runCredential([]string{"set", `.\a`}, r.env); err == nil || !strings.Contains(err.Error(), "differ") || len(r.stored) != 0 {
		t.Fatalf("mismatch: %v %v", err, r.stored)
	}
	r = newCredRig(true, "", "")
	if err := runCredential([]string{"set", `.\a`}, r.env); err == nil || len(r.stored) != 0 {
		t.Fatalf("empty: %v", err)
	}
	r = newCredRig(false)
	if err := runCredential([]string{"set", `.\a`}, r.env); err == nil || !strings.Contains(err.Error(), "--password-stdin") {
		t.Fatalf("no terminal: %v", err)
	}
	r = newCredRig(true, "p", "p")
	if err := runCredential([]string{"set"}, r.env); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("no account: %v", err)
	}
	// there is no flag that carries the password
	if err := runCredential([]string{"set", `.\a`, "--password", "x"}, r.env); err == nil {
		t.Fatal("--password must not exist")
	}
}

func TestCredentialSetFromStdin(t *testing.T) {
	r := newCredRig(false)
	r.env.stdin = strings.NewReader(cliTestPassword + "\r\nignored\n")
	if err := runCredential([]string{"set", `.\a`, "--password-stdin"}, r.env); err != nil || r.stored[`.\a`] != cliTestPassword {
		t.Fatalf("stdin: %v %v", err, r.stored)
	}
	r = newCredRig(false)
	r.env.stdin = strings.NewReader("\n")
	if err := runCredential([]string{"set", `.\a`, "--password-stdin"}, r.env); err == nil {
		t.Fatal("empty line accepted")
	}
}

func TestCredentialListVerifyRemove(t *testing.T) {
	r := newCredRig(true)
	if err := runCredential([]string{"list"}, r.env); err != nil || r.out.String() != ".\\a\nCORP\\b\n" {
		t.Fatalf("list: %v %q", err, r.out.String())
	}
	r = newCredRig(true)
	r.verifyErr = errors.New("log CORP\\b on: the account is locked out")
	if err := runCredential([]string{"verify", `CORP\b`}, r.env); err == nil || !strings.Contains(err.Error(), "locked out") {
		t.Fatalf("verify: %v", err)
	}
	r = newCredRig(true)
	if err := runCredential([]string{"rm", `.\a`}, r.env); err != nil || !strings.Contains(r.out.String(), "no stored credential") {
		t.Fatalf("rm none: %v %q", err, r.out.String())
	}
	r = newCredRig(true)
	r.removeHad = true
	if err := runCredential([]string{"rm", `.\a`}, r.env); err != nil || !strings.Contains(r.out.String(), "deleted") {
		t.Fatalf("rm: %v %q", err, r.out.String())
	}
	if err := runCredential([]string{"frobnicate"}, r.env); err == nil {
		t.Fatal("unknown verb accepted")
	}
}

func TestCredentialPermissionErrorSaysElevated(t *testing.T) {
	r := newCredRig(true, "p", "p")
	r.storeErr = os.ErrPermission
	if err := runCredential([]string{"set", `.\a`}, r.env); err == nil || !strings.Contains(err.Error(), "elevated shell") {
		t.Fatalf("err = %v", err)
	}
}

func TestStartRunAsFlagAndDescribeRow(t *testing.T) {
	fs, o := newStartFlagSet()
	if err := fs.Parse([]string{"--run-as", ` CORP\svc `}); err != nil {
		t.Fatal(err)
	}
	c, err := buildStartConfig(o, "app.exe", nil)
	if err != nil || c.RunAs != `CORP\svc` {
		t.Fatalf("config %+v %v", c, err)
	}
}
