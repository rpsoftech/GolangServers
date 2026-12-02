package hub

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The OpenAPI spec (openapi.yaml) is the description of the hub API. These
// tests keep it equal to the routes the hub registers: see
// docs/knowledge-base/pm2go-api.md.

// codeRoute is one route the hub registers.
type codeRoute struct {
	Method, Path string
	Role         string // viewer, operator, admin; public = no role check at the mux
	SessionOnly  bool   // requireSession: API tokens are refused
}

func (r codeRoute) key() string { return r.Method + " " + r.Path }

// selfGuarded lists routes whose handler checks the caller itself, so the mux
// registration looks public. The value is the role the spec must state.
var selfGuarded = map[string]string{
	"GET /metrics": roleViewer, // API token only, checked in metricsToken
}

// specOnlyPublic are the roles the spec may state for a route the mux registers
// without a role wrapper: "public" (nothing) or "agent" (an agent key).
var specOnlyPublic = map[string]bool{"public": true, "agent": true}

// scanRoutes reads every non-test file of the hub package with go/ast and
// returns the routes registered through mux.Handle / mux.HandleFunc. The
// pattern is a string literal or a literal joined with a string constant. The
// role comes from the wrapper around the handler: viewer(...), operator(...),
// admin(...), or the requireSession / guard helpers with a role constant.
func scanRoutes(t *testing.T) map[string]codeRoute {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, af)
	}
	consts := map[string]string{}
	for _, af := range parsed {
		for _, d := range af.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						if bl, ok := vs.Values[i].(*ast.BasicLit); ok && bl.Kind == token.STRING {
							if s, err := strconv.Unquote(bl.Value); err == nil {
								consts[n.Name] = s
							}
						}
					}
				}
			}
		}
	}
	var str func(e ast.Expr) (string, bool)
	str = func(e ast.Expr) (string, bool) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		case *ast.Ident:
			s, ok := consts[v.Name]
			return s, ok
		case *ast.BinaryExpr:
			if v.Op != token.ADD {
				return "", false
			}
			l, ok1 := str(v.X)
			r, ok2 := str(v.Y)
			return l + r, ok1 && ok2
		}
		return "", false
	}
	roleConst := map[string]string{"roleViewer": roleViewer, "roleOperator": roleOperator, "roleAdmin": roleAdmin}
	out := map[string]codeRoute{}
	for _, af := range parsed {
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "mux" {
				return true
			}
			pos := fset.Position(call.Pos())
			pat, ok := str(call.Args[0])
			if !ok {
				t.Errorf("%s: route pattern is not a literal the route check can read", pos)
				return true
			}
			method, path, ok := strings.Cut(pat, " ")
			if !ok {
				t.Errorf("%s: route %q has no method: every hub route is registered as \"METHOD /path\"", pos, pat)
				return true
			}
			r := codeRoute{Method: method, Path: path, Role: "public"}
			if c, ok := call.Args[1].(*ast.CallExpr); ok {
				switch f := c.Fun.(type) {
				case *ast.Ident: // viewer(...), operator(...), admin(...)
					if f.Name == roleViewer || f.Name == roleOperator || f.Name == roleAdmin {
						r.Role = f.Name
					}
				case *ast.SelectorExpr: // a.auth.requireSession(roleX, h), a.auth.guard(roleX, ...)
					if (f.Sel.Name == "requireSession" || f.Sel.Name == "guard") && len(c.Args) > 0 {
						if id, ok := c.Args[0].(*ast.Ident); ok && roleConst[id.Name] != "" {
							r.Role = roleConst[id.Name]
							r.SessionOnly = f.Sel.Name == "requireSession"
						}
					}
				}
			}
			if g, ok := selfGuarded[r.key()]; ok {
				r.Role = g
			}
			if old, ok := out[r.key()]; ok && old.Role != "public" { // the same route on a second mux (metrics listener)
				return true
			}
			out[r.key()] = r
			return true
		})
	}
	delete(out, "GET /") // the dashboard files
	return out
}

type specOp struct {
	Method, Path string
	Role         string
	SessionOnly  bool
	OperationID  string
	Tags         []string
	Params       map[string]bool // path parameters declared (inline or by $ref)
}

func (o specOp) key() string { return o.Method + " " + o.Path }

var httpMethods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "patch": true, "head": true, "options": true}
var pathParamRE = regexp.MustCompile(`\{([^}/]+)\}`)

type specDoc struct {
	root map[string]any
	ops  map[string]specOp
	errs []string
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// resolve follows a local "#/..." $ref one level (the reader accepts refs into components only).
func (d *specDoc) resolve(v any) map[string]any {
	m := asMap(v)
	ref, ok := m["$ref"].(string)
	if !ok {
		return m
	}
	cur := any(d.root)
	for _, seg := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		cur = asMap(cur)[seg]
	}
	r := asMap(cur)
	if r == nil {
		d.errs = append(d.errs, fmt.Sprintf("$ref %s does not resolve", ref))
	}
	return r
}

// readSpec parses openapi.yaml strictly: only the structure the checks need,
// and every problem is collected instead of stopping at the first one.
func readSpec(data []byte) *specDoc {
	d := &specDoc{ops: map[string]specOp{}}
	if err := yaml.Unmarshal(data, &d.root); err != nil {
		d.errs = append(d.errs, "openapi.yaml does not parse: "+err.Error())
		return d
	}
	if v, _ := d.root["openapi"].(string); !strings.HasPrefix(v, "3.1.") {
		d.errs = append(d.errs, fmt.Sprintf("openapi must be a 3.1.x version, got %q", v))
	}
	for _, k := range []string{"info", "paths", "components"} {
		if asMap(d.root[k]) == nil {
			d.errs = append(d.errs, "missing top level key "+k)
		}
	}
	ids := map[string]string{}
	paths := asMap(d.root["paths"])
	for path, pv := range paths {
		pi := asMap(pv)
		for mk, ov := range pi {
			if !httpMethods[mk] {
				if mk != "parameters" && mk != "summary" && mk != "description" {
					d.errs = append(d.errs, fmt.Sprintf("%s: unexpected key %q in a path item", path, mk))
				}
				continue
			}
			op := asMap(ov)
			o := specOp{Method: strings.ToUpper(mk), Path: path, Params: map[string]bool{}}
			where := o.key()
			if _, dup := d.ops[where]; dup {
				d.errs = append(d.errs, where+": listed twice")
			}
			o.Role, _ = op["x-pm2go-role"].(string)
			o.SessionOnly, _ = op["x-pm2go-session-only"].(bool)
			o.OperationID, _ = op["operationId"].(string)
			for _, tg := range asList(op["tags"]) {
				if s, ok := tg.(string); ok {
					o.Tags = append(o.Tags, s)
				}
			}
			if o.OperationID == "" {
				d.errs = append(d.errs, where+": operationId is missing")
			} else if prev, dup := ids[o.OperationID]; dup {
				d.errs = append(d.errs, fmt.Sprintf("%s: operationId %q is already used by %s", where, o.OperationID, prev))
			} else {
				ids[o.OperationID] = where
			}
			if len(o.Tags) == 0 {
				d.errs = append(d.errs, where+": tags is missing (the Postman folders come from it)")
			}
			if o.Role == "" {
				d.errs = append(d.errs, where+": x-pm2go-role is missing")
			}
			if len(asMap(op["responses"])) == 0 {
				d.errs = append(d.errs, where+": responses is missing")
			}
			for _, plist := range [][]any{asList(pi["parameters"]), asList(op["parameters"])} {
				for _, pv := range plist {
					p := d.resolve(pv)
					if p["in"] == "path" {
						name, _ := p["name"].(string)
						o.Params[name] = true
						if req, _ := p["required"].(bool); !req {
							d.errs = append(d.errs, fmt.Sprintf("%s: path parameter %q must be required: true", where, name))
						}
					}
				}
			}
			d.ops[where] = o
		}
	}
	return d
}

func loadSpec(t *testing.T) *specDoc {
	t.Helper()
	d := readSpec(openAPISpec)
	return d
}

func (d *specDoc) sortedKeys() []string {
	var ks []string
	for k := range d.ops {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// TestOpenAPIMatchesRoutes is the route check: the spec and the registered
// routes must describe the same set, with the same roles and path parameters.
// Every mismatch is listed in one failure.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	spec := loadSpec(t)
	code := scanRoutes(t)
	errs := append([]string(nil), spec.errs...)
	var ckeys []string
	for k := range code {
		ckeys = append(ckeys, k)
	}
	sort.Strings(ckeys)
	for _, k := range ckeys {
		c := code[k]
		o, ok := spec.ops[k]
		if !ok {
			errs = append(errs, fmt.Sprintf("route %s (role %s) is registered but missing from openapi.yaml", k, c.Role))
			continue
		}
		if c.Role == "public" {
			if !specOnlyPublic[o.Role] {
				errs = append(errs, fmt.Sprintf("%s: registered without a role check, but the spec says x-pm2go-role %q (want public or agent)", k, o.Role))
			}
		} else if o.Role != c.Role {
			errs = append(errs, fmt.Sprintf("%s: registered with role %s, the spec says x-pm2go-role %q", k, c.Role, o.Role))
		}
		if o.SessionOnly != c.SessionOnly {
			errs = append(errs, fmt.Sprintf("%s: session-only is %v in the code and %v (x-pm2go-session-only) in the spec", k, c.SessionOnly, o.SessionOnly))
		}
	}
	for _, k := range spec.sortedKeys() {
		o := spec.ops[k]
		if _, ok := code[k]; !ok {
			errs = append(errs, fmt.Sprintf("openapi.yaml lists %s but the hub does not register that route", k))
		}
		want := map[string]bool{}
		for _, m := range pathParamRE.FindAllStringSubmatch(o.Path, -1) {
			want[m[1]] = true
			if !o.Params[m[1]] {
				errs = append(errs, fmt.Sprintf("%s: path parameter {%s} is not declared", k, m[1]))
			}
		}
		for p := range o.Params {
			if !want[p] {
				errs = append(errs, fmt.Sprintf("%s: declares path parameter %q that is not in the path", k, p))
			}
		}
	}
	for _, e := range errs {
		t.Error(e)
	}
}

// TestOpenAPIRoutesAnswer sends every spec route to a real handler without
// credentials. A route the mux does not know answers 404 or 405; a known one
// answers 401 (role routes) or anything else (public routes). This catches a
// route the scanner reads from source but Handler() never mounts.
func TestOpenAPIRoutesAnswer(t *testing.T) {
	spec := loadSpec(t)
	srv, _, _ := newAPI(t)
	for _, k := range spec.sortedKeys() {
		o := spec.ops[k]
		if o.Role != roleViewer && o.Role != roleOperator && o.Role != roleAdmin {
			continue
		}
		p := pathParamRE.ReplaceAllString(o.Path, "x")
		body := ""
		if o.Method == "POST" || o.Method == "PUT" {
			body = "{}"
		}
		if code := do(t, srv, o.Method, p, body, authz{}).StatusCode; code != 401 {
			t.Errorf("%s without credentials = %d, want 401: is the route mounted by Handler()?", k, code)
		}
	}
}

// TestOpenAPIServed checks GET /api/openapi.yaml: viewer role, the embedded file.
func TestOpenAPIServed(t *testing.T) {
	srv, api, _ := newAPI(t)
	if r := do(t, srv, "GET", "/api/openapi.yaml", "", authz{}); r.StatusCode != 401 {
		t.Fatalf("without login = %d, want 401", r.StatusCode)
	}
	viewer := authz{cookie: mkSession(t, api, mkUser(t, api, "v", roleViewer))}
	r := do(t, srv, "GET", "/api/openapi.yaml", "", viewer)
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("viewer = %d", r.StatusCode)
	}
	b, _ := io.ReadAll(r.Body)
	disk, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(disk) {
		t.Fatal("the served spec differs from openapi.yaml")
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/yaml") {
		t.Fatalf("content type %q", ct)
	}
}

// TestOpenAPIReaderCatchesMistakes feeds the reader broken specs: the check
// itself must notice each class of mistake (the mutation checks of the issue).
func TestOpenAPIReaderCatchesMistakes(t *testing.T) {
	good := `
openapi: 3.1.0
info: {title: t, version: "1"}
components: {}
paths:
  /a/{id}:
    get:
      operationId: getA
      tags: [x]
      x-pm2go-role: viewer
      parameters: [{name: id, in: path, required: true, schema: {type: string}}]
      responses: {"200": {description: ok}}
`
	if d := readSpec([]byte(good)); len(d.errs) != 0 {
		t.Fatalf("good spec reported %v", d.errs)
	}
	cases := map[string]string{
		"missing role":   strings.Replace(good, "x-pm2go-role: viewer", "", 1),
		"no operationId": strings.Replace(good, "operationId: getA", "", 1),
		"no tags":        strings.Replace(good, "tags: [x]", "", 1),
		"old version":    strings.Replace(good, "3.1.0", "3.0.3", 1),
		"no responses":   strings.Replace(good, `responses: {"200": {description: ok}}`, "", 1),
		"bad ref":        strings.Replace(good, "{name: id, in: path, required: true, schema: {type: string}}", `{$ref: "#/components/parameters/nope"}`, 1),
	}
	for name, src := range cases {
		if d := readSpec([]byte(src)); len(d.errs) == 0 {
			t.Errorf("%s: the reader accepted a broken spec", name)
		}
	}
}
