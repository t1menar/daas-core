package ops_test

import (
	"testing"

	"github.com/t1menar/daas-core/internal/ops"
)

func TestCanonicalJSONSortsNestedKeys(t *testing.T) {
	got, err := ops.CanonicalJSON([]byte(`{"z":{"b":1,"a":2},"a":[{"k":1,"a":2}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":[{"a":2,"k":1}],"z":{"a":2,"b":1}}`
	if string(got) != want {
		t.Fatalf("канон %s", got)
	}
}

func TestCanonicalJSONKeepsNumberText(t *testing.T) {
	got, err := ops.CanonicalJSON([]byte(`{"n":10000000000000000000,"s":"a b"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"n":10000000000000000000,"s":"a b"}`
	if string(got) != want {
		t.Fatalf("канон %s", got)
	}
}

func TestCanonicalJSONDropsWhitespace(t *testing.T) {
	got, err := ops.CanonicalJSON([]byte(" { \"b\" : 1 , \"a\" : 2 } "))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":2,"b":1}` {
		t.Fatalf("канон %s", got)
	}
}

func TestCanonicalJSONRejectsBroken(t *testing.T) {
	if _, err := ops.CanonicalJSON([]byte(`{`)); err == nil {
		t.Fatal("битый json принят")
	}
	if _, err := ops.CanonicalJSON([]byte(`{"a":1}{"b":2}`)); err == nil {
		t.Fatal("второй json принят")
	}
}
