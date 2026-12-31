//go:build browser

package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
)

func TestBrowser(t *testing.T) {
	db, err := openDatabase(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(db.routes())
	defer server.Close()
	cmd := exec.Command("node", "browser-check.cjs", server.URL)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
