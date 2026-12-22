package main

import (
	"github.com/go-chi/chi/v5"
	"net/http"
	"strings"
	"testing"
)

func TestDuplicateRoute(t *testing.T) {
	r := &recorder{Router: chi.NewRouter(), seen: map[string]string{}}
	fn := func(http.ResponseWriter, *http.Request) {}
	r.Get("/nodes/{id}", fn)
	r.Get("/nodes/{node}", fn)
	if r.err == nil || !strings.Contains(r.err.Error(), "/nodes/{node}") {
		t.Fatal(r.err)
	}
}
func TestUnassignedTask(t *testing.T) {
	for _, s := range []string{`if j.Kind=="ORPHAN"{}`, `_ = operationSubmission{kind:"ORPHAN"}`, `_="insert into tasks(id,task_type) values(?, 'ORPHAN')"`} {
		r := report{map[string]int{}, map[string]bool{}, map[string]bool{}}
		err := r.file("internal/taskworker/host.go", "package taskworker\nfunc f(){"+s+"}")
		if err == nil || !strings.Contains(err.Error(), "ORPHAN") || !strings.Contains(err.Error(), "host.go:2") {
			t.Fatal(s, err)
		}
	}
}
func TestCrossModuleAccess(t *testing.T) {
	r := report{map[string]int{}, map[string]bool{}, map[string]bool{}}
	err := r.file("internal/control/node_actions.go", `package control
 import "github.com/Yui100901/veyops/internal/gitssh"
 func run(){ exec("update services set name=?") }`)
	if err != nil || len(r.edges) != 2 {
		t.Fatal(r.edges, err)
	}
}
