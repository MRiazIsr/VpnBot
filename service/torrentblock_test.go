package service

import (
	"reflect"
	"slices"
	"testing"
)

func TestParseTrackerList(t *testing.T) {
	exact, suffix := parseTrackerList("# комментарий\n\nfull:a.example.com\ndomain:b.example\nc.example @ads\nregexp:^x$\nkeyword:y\ninclude:z\n  FULL:D.Example  \n")
	if want := []string{"a.example.com", "d.example"}; !reflect.DeepEqual(exact, want) {
		t.Errorf("exact = %v, want %v", exact, want)
	}
	if want := []string{"b.example", "c.example"}; !reflect.DeepEqual(suffix, want) {
		t.Errorf("suffix = %v, want %v", suffix, want)
	}
}

func TestEmbeddedTrackerList(t *testing.T) {
	exact, suffix := parseTrackerList(trackerListRaw)
	if n := len(exact) + len(suffix); n < 400 {
		t.Fatalf("в списке трекеров %d доменов, ожидалось >= 400", n)
	}
	for _, d := range []string{"tracker.opentrackr.org", "bt4.t-ru.org", "retracker.local"} {
		if !slices.Contains(exact, d) {
			t.Errorf("exact без %q", d)
		}
	}
	for _, d := range []string{"t-ru.org", "torrent.eu.org"} {
		if !slices.Contains(suffix, d) {
			t.Errorf("suffix без %q", d)
		}
	}
}
