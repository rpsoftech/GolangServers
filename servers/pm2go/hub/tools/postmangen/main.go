// Command postmangen writes the Postman collection of the hub API from
// hub/openapi.yaml. The output is deterministic (sorted, no timestamps, no
// random ids), so CI can regenerate it and fail on a diff.
//
//	go run ./servers/pm2go/hub/tools/postmangen            (from the repository root)
//	go run ./servers/pm2go/hub/tools/postmangen -check     (exit 1 when the file is stale)
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	defaultSpec = "servers/pm2go/hub/openapi.yaml"
	defaultOut  = "servers/pm2go/hub/postman/pm2go-hub.postman_collection.json"
	schemaURL   = "https://schema.getpostman.com/json/collection/v2.1.0/collection.json"
)

func main() {
	spec := flag.String("spec", defaultSpec, "OpenAPI file")
	out := flag.String("out", defaultOut, "Postman collection file")
	check := flag.Bool("check", false, "do not write; exit 1 when the file differs")
	flag.Parse()
	src, err := os.ReadFile(*spec)
	if err != nil {
		fatal(err)
	}
	data, err := generate(src)
	if err != nil {
		fatal(err)
	}
	if *check {
		cur, _ := os.ReadFile(*out)
		if !bytes.Equal(cur, data) {
			fmt.Fprintf(os.Stderr, "%s is stale: run go run ./servers/pm2go/hub/tools/postmangen\n", *out)
			os.Exit(1)
		}
		return
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "postmangen:", err)
	os.Exit(1)
}

type m = map[string]any

func asMap(v any) m {
	x, _ := v.(map[string]any)
	return x
}

func asList(v any) []any {
	x, _ := v.([]any)
	return x
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

var methodOrder = []string{"get", "post", "put", "patch", "delete"}

// generate turns the OpenAPI document into the collection JSON (indented, newline at the end).
func generate(spec []byte) ([]byte, error) {
	var root m
	if err := yaml.Unmarshal(spec, &root); err != nil {
		return nil, fmt.Errorf("parse spec: %w", err)
	}
	info := asMap(root["info"])
	// Folders follow the order of the spec's tag list; a tag that is not listed goes last, sorted.
	var tagOrder []string
	tagDesc := map[string]string{}
	for _, t := range asList(root["tags"]) {
		tm := asMap(t)
		tagOrder = append(tagOrder, str(tm["name"]))
		tagDesc[str(tm["name"])] = str(tm["description"])
	}
	resolve := func(v any) m {
		x := asMap(v)
		ref := str(x["$ref"])
		if ref == "" {
			return x
		}
		var cur any = root
		for _, seg := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cur = asMap(cur)[seg]
		}
		return asMap(cur)
	}
	byTag := map[string][]m{}
	paths := asMap(root["paths"])
	var pkeys []string
	for p := range paths {
		pkeys = append(pkeys, p)
	}
	sort.Strings(pkeys)
	for _, p := range pkeys {
		item := asMap(paths[p])
		for _, mk := range methodOrder {
			op := asMap(item[mk])
			if op == nil {
				continue
			}
			tag := "other"
			if tags := asList(op["tags"]); len(tags) > 0 {
				tag = str(tags[0])
			}
			byTag[tag] = append(byTag[tag], request(p, mk, op, item, resolve))
		}
	}
	var extra []string
	for t := range byTag {
		listed := false
		for _, o := range tagOrder {
			listed = listed || o == t
		}
		if !listed {
			extra = append(extra, t)
		}
	}
	sort.Strings(extra)
	tagOrder = append(tagOrder, extra...)
	var folders []m
	for _, t := range tagOrder {
		if len(byTag[t]) == 0 {
			continue
		}
		f := m{"name": t, "item": byTag[t]}
		if d := tagDesc[t]; d != "" {
			f["description"] = d
		}
		folders = append(folders, f)
	}
	col := m{
		"info": m{
			"name":        str(info["title"]),
			"description": strings.TrimSpace(str(info["description"])),
			"schema":      schemaURL,
		},
		"auth": bearer("{{token}}"),
		"variable": []m{
			{"key": "baseUrl", "value": "http://localhost:8080", "description": "Hub address, scheme and port included"},
			{"key": "token", "value": "", "description": "API token from POST /api/tokens (its role cap limits what it may do)"},
			{"key": "agentKey", "value": "", "description": "Agent key, only for /agent/* requests"},
		},
		"item": folders,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(col); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func bearer(v string) m {
	return m{"type": "bearer", "bearer": []m{{"key": "token", "value": v, "type": "string"}}}
}

func request(path, method string, op, pathItem m, resolve func(any) m) m {
	var segs []string
	var vars []m
	for _, s := range strings.Split(strings.Trim(path, "/"), "/") {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			name := s[1 : len(s)-1]
			segs = append(segs, ":"+name)
			vars = append(vars, m{"key": name, "value": ""})
			continue
		}
		segs = append(segs, s)
	}
	var query []m
	var params []any
	params = append(params, asList(pathItem["parameters"])...)
	params = append(params, asList(op["parameters"])...)
	for _, pv := range params {
		p := resolve(pv)
		switch str(p["in"]) {
		case "query":
			q := m{"key": str(p["name"]), "value": "", "disabled": true}
			if d := str(p["description"]); d != "" {
				q["description"] = d
			}
			query = append(query, q)
		case "path":
			for i := range vars {
				if vars[i]["key"] == str(p["name"]) {
					if d := str(p["description"]); d != "" {
						vars[i]["description"] = d
					}
				}
			}
		}
	}
	raw := "{{baseUrl}}/" + strings.Join(segs, "/")
	url := m{"host": []string{"{{baseUrl}}"}, "path": segs}
	if len(query) > 0 {
		url["query"] = query
	}
	if len(vars) > 0 {
		url["variable"] = vars
	}
	url["raw"] = raw
	role := str(op["x-pm2go-role"])
	desc := "Role: " + role
	if b, _ := op["x-pm2go-session-only"].(bool); b {
		desc += " (session only: API tokens are refused)"
	}
	if d := strings.TrimSpace(str(op["description"])); d != "" {
		desc += "\n\n" + d
	}
	req := m{
		"method":      strings.ToUpper(method),
		"header":      []m{},
		"url":         url,
		"description": desc,
	}
	switch role {
	case "public":
		req["auth"] = m{"type": "noauth"}
	case "agent":
		req["auth"] = bearer("{{agentKey}}")
	}
	if rb := resolve(op["requestBody"]); rb != nil {
		if j := asMap(asMap(rb["content"])["application/json"]); j != nil {
			body, _ := json.MarshalIndent(exampleOf(j), "", "  ")
			req["header"] = []m{{"key": "Content-Type", "value": "application/json"}}
			req["body"] = m{"mode": "raw", "raw": string(body), "options": m{"raw": m{"language": "json"}}}
		}
	}
	item := m{"name": str(op["summary"]), "request": req}
	if ex := responseExample(op, resolve); ex != nil {
		item["response"] = []m{ex}
	}
	return item
}

// exampleOf returns the example of a media type: example, the first of examples
// (sorted by name), or an empty object.
func exampleOf(media m) any {
	if e, ok := media["example"]; ok {
		return e
	}
	if exs := asMap(media["examples"]); len(exs) > 0 {
		var names []string
		for n := range exs {
			names = append(names, n)
		}
		sort.Strings(names)
		return asMap(exs[names[0]])["value"]
	}
	return m{}
}

// responseExample keeps the first success response that has a JSON example.
func responseExample(op m, resolve func(any) m) m {
	resp := asMap(op["responses"])
	var codes []string
	for c := range resp {
		if strings.HasPrefix(c, "2") {
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	for _, c := range codes {
		r := resolve(resp[c])
		j := asMap(asMap(r["content"])["application/json"])
		ex, ok := j["example"]
		if !ok {
			continue
		}
		body, _ := json.MarshalIndent(ex, "", "  ")
		code, _ := strconv.Atoi(c)
		return m{"name": c + " " + str(r["description"]), "status": str(r["description"]), "code": code,
			"header": []m{{"key": "Content-Type", "value": "application/json"}}, "body": string(body)}
	}
	return nil
}
