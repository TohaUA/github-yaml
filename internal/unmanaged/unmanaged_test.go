package unmanaged

import (
	"reflect"
	"testing"
)

func TestDiff(t *testing.T) {
	missing, mism := Diff([]string{"a", "b", "c", "MixedCase"}, []string{"a", "c", "mixedcase"})
	if want := []string{"b"}; !reflect.DeepEqual(missing, want) {
		t.Fatalf("missing %v, want %v", missing, want)
	}
	if want := [][2]string{{"MixedCase", "mixedcase"}}; !reflect.DeepEqual(mism, want) {
		t.Fatalf("mismatch %v, want %v", mism, want)
	}
}

func TestDiffClean(t *testing.T) {
	missing, mism := Diff([]string{"a"}, []string{"a", "only-in-config"})
	if len(missing) != 0 || len(mism) != 0 {
		t.Fatalf("got %v %v", missing, mism)
	}
}

func TestDiffSorted(t *testing.T) {
	missing, _ := Diff([]string{"z", "m", "a"}, nil)
	if want := []string{"a", "m", "z"}; !reflect.DeepEqual(missing, want) {
		t.Fatalf("got %v", missing)
	}
}
