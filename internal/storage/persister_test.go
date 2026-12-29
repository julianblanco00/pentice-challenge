package storage_test

import (
	"testing"

	"pentice-booking/internal/storage"
)

func TestFilePersisterRoundTrip(t *testing.T) {
	ctx := t.Context()
	p := storage.NewFilePersister(t.TempDir())

	if data, err := p.Load(ctx, "t"); err != nil || data != nil {
		t.Fatalf("missing table: data=%q err=%v", data, err)
	}
	if err := p.Save(ctx, "t", []byte("v1")); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(ctx, "t", []byte("v2")); err != nil {
		t.Fatal(err)
	}
	if data, err := p.Load(ctx, "t"); err != nil || string(data) != "v2" {
		t.Fatalf("got %q %v", data, err)
	}
}
