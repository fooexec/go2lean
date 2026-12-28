package main

import (
	"reflect"
	"testing"
)

// -conc-accept-race entries split at ';', a pair's parts trimmed (#488).
func TestAcceptRaces(t *testing.T) {
	got := acceptRaces(" a.c:10 , b.c:20; c.c:5 ;; ")
	want := []string{"a.c:10,b.c:20", "c.c:5"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("acceptRaces = %q, want %q", got, want)
	}
	if got := acceptRaces(""); got != nil {
		t.Errorf("acceptRaces(\"\") = %q, want nil", got)
	}
}
