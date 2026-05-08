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
			_, _ = a.snapshotParsed("id")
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
	got, _ := a.snapshotParsed("x")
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

func TestSnapshotIsRaceSafeAgainstMutate(t *testing.T) {
	a := newAppWithDataDir(t.TempDir())
	a.setParsed(&parser.SubtitleFile{ID: "race", Source: "embedded"})

	stop := make(chan struct{})
	var writers, readers sync.WaitGroup

	// Writer: keep flipping Events between empty and populated.
	writers.Add(1)
	go func() {
		defer writers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			a.mutateParsed("race", func(sf *parser.SubtitleFile) {
				sf.Events = []parser.SubtitleEvent{{StyleName: "x"}}
			})
			a.mutateParsed("race", func(sf *parser.SubtitleFile) {
				sf.Events = nil
			})
		}
	}()

	// Readers: snapshot and read fields off the snapshot.
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for j := 0; j < 1000; j++ {
				snap, ok := a.snapshotParsed("race")
				if !ok {
					t.Errorf("snapshotParsed lost the entry")
					return
				}
				_ = snap.Source
				_ = snap.Path
				_ = len(snap.Events)
			}
		}()
	}

	readers.Wait()
	close(stop)
	writers.Wait()
}
