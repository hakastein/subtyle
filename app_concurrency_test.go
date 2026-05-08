package main

import (
	"sync"
	"testing"

	"subtitles-editor/internal/parser"
)

func TestParsedFilesHelpersRaceClean(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			a.setParsed(&parser.SubtitleFile{ID: "id"})
		}(i)
		go func() {
			defer wg.Done()
			_, _ = a.getParsed("id")
		}()
	}
	wg.Wait()
}

func TestMutateParsedFound(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())
	a.setParsed(&parser.SubtitleFile{ID: "x", Source: "embedded"})

	ok := a.mutateParsed("x", func(sf *parser.SubtitleFile) {
		sf.Source = "external"
	})
	if !ok {
		t.Fatal("expected mutateParsed to return true")
	}
	got, _ := a.getParsed("x")
	if got.Source != "external" {
		t.Errorf("got Source=%q", got.Source)
	}
}

func TestMutateParsedNotFound(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())
	if ok := a.mutateParsed("missing", func(_ *parser.SubtitleFile) {}); ok {
		t.Error("expected false for missing id")
	}
}
