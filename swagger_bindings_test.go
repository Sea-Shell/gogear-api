package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	docs "github.com/Sea-Shell/gogear-api/pkg/docs"
)

// The Swagger drift check in CI proves the committed files equal what the
// annotations generate; it cannot tell whether an annotation is right. A
// handler reads its path parameter by the name its route registers
// (c.Param("category")), and a client generated from Swagger sends the name
// the annotation declares, so the two must be the same. These tests hold every
// documented operation to the route table newRouter registers, which is the
// table production serves, so a renamed parameter, a wrong verb or a path no
// route answers fails here and not in a client.

type swaggerParameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
}

type swaggerOperation struct {
	Parameters []swaggerParameter `json:"parameters"`
}

type swaggerDocument struct {
	Paths map[string]map[string]swaggerOperation `json:"paths"`
}

var swaggerPathParam = regexp.MustCompile(`\{([^}]+)\}`)

// swaggerProblems returns one line per way the document's path bindings differ
// from routes ("METHOD /gin/path" for each registered route).
func swaggerProblems(doc swaggerDocument, routes map[string]bool) []string {
	var problems []string
	for path, operations := range doc.Paths {
		ginPath := swaggerPathParam.ReplaceAllString(path, ":$1")
		templated := map[string]bool{}
		for _, m := range swaggerPathParam.FindAllStringSubmatch(path, -1) {
			templated[m[1]] = true
		}
		for method, op := range operations {
			where := fmt.Sprintf("%s %s", strings.ToUpper(method), path)
			if !routes[strings.ToUpper(method)+" "+ginPath] {
				problems = append(problems, where+": no registered route answers this method and path (parameter names must match the route's)")
			}
			declared := map[string]bool{}
			for _, p := range op.Parameters {
				if p.In != "path" {
					continue
				}
				declared[p.Name] = true
				if !templated[p.Name] {
					problems = append(problems, fmt.Sprintf("%s: path parameter %q is not in the path template", where, p.Name))
				}
				if !p.Required {
					problems = append(problems, fmt.Sprintf("%s: path parameter %q is not required", where, p.Name))
				}
			}
			for name := range templated {
				if !declared[name] {
					problems = append(problems, fmt.Sprintf("%s: the path template names {%s} but no path parameter is declared with that name", where, name))
				}
			}
		}
	}
	sort.Strings(problems)
	return problems
}

func TestSwaggerPathBindingsMatchTheRouteTable(t *testing.T) {
	router, _, _ := wiredRouter(t)
	routes := map[string]bool{}
	for _, r := range router.Routes() {
		routes[r.Method+" "+r.Path] = true
	}

	committed, err := os.ReadFile("docs/swagger.json")
	if err != nil {
		t.Fatalf("read docs/swagger.json: %v", err)
	}
	for name, raw := range map[string]string{
		"the document the service serves (pkg/docs)": docs.SwaggerInfo.ReadDoc(),
		"docs/swagger.json":                          string(committed),
	} {
		var doc swaggerDocument
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("%s is not valid JSON: %v", name, err)
		}
		if len(doc.Paths) == 0 {
			t.Fatalf("%s documents no paths", name)
		}
		for _, p := range swaggerProblems(doc, routes) {
			t.Errorf("%s: %s", name, p)
		}
	}
}

// The check above must fail for the defects it exists to catch; otherwise a
// green result proves nothing.
func TestSwaggerPathBindingsCheckRejectsMismatches(t *testing.T) {
	routes := map[string]bool{"POST /api/v1/category/:category/update": true}
	build := func(path, paramName string, required bool) swaggerDocument {
		return swaggerDocument{Paths: map[string]map[string]swaggerOperation{
			path: {"post": {Parameters: []swaggerParameter{{Name: paramName, In: "path", Required: required}}}},
		}}
	}

	if got := swaggerProblems(build("/api/v1/category/{category}/update", "category", true), routes); len(got) != 0 {
		t.Fatalf("a correct binding reported problems: %v", got)
	}
	for name, doc := range map[string]swaggerDocument{
		"parameter named differently from the template": build("/api/v1/category/{category}/update", "categoryID", true),
		"template named differently from the route":     build("/api/v1/category/{categoryID}/update", "categoryID", true),
		"unknown path":                build("/api/v1/category/{category}/rename", "category", true),
		"path parameter not required": build("/api/v1/category/{category}/update", "category", false),
	} {
		if got := swaggerProblems(doc, routes); len(got) == 0 {
			t.Errorf("%s: no problem reported", name)
		}
	}
}
