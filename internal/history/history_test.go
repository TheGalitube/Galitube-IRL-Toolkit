package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSession(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := filepath.Join(dir, now.AddDate(0, 0, -91).Format(layout)+".jsonl")
	foreign := filepath.Join(dir, "important.jsonl")
	os.WriteFile(old, []byte("{}\n"), 0o600)
	os.WriteFile(foreign, nil, 0o600)
	s, err := Open(dir, 90)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("old stream not deleted")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("foreign file deleted")
	}
	for i := range int64(13) {
		p := Point{T: now.Unix() + i*5, Kbps: 4000}
		if i == 6 {
			p = Point{T: p.T, Event: "offline"}
		}
		if err := s.Add(p); err != nil {
			t.Fatal(err)
		}
	}
	if l := s.List(10); len(l) != 1 || l[0].Finished {
		t.Fatalf("%+v", l)
	}
	sum, ok := s.End()
	if !ok || sum.Seconds != 60 || sum.AvgKbps != 4000 || sum.Outages != 1 || !sum.Finished {
		t.Fatalf("%+v", sum)
	}
	// power failure in the middle of a line
	f, _ := os.OpenFile(s.path(sum.ID), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"t":12`)
	f.Close()
	if _, pts, err := s.Read(sum.ID); err != nil || len(pts) != 13 {
		t.Fatal(len(pts), err)
	}
	if _, _, err := s.Read("../../etc/passwd"); err != ErrNotFound {
		t.Fatal("path traversal possible")
	}
}
