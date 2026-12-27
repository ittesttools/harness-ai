package main

import "testing"

func TestOpener(t *testing.T) {
	if opener("darwin") != "/usr/bin/open" || opener("linux") != "xdg-open" {
		t.Fatal("programma sbagliato")
	}
}
