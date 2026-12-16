package catalog

import (
	"slices"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func TestOpenStoreClearsLegacyTagHistory(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir, "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(Item{Asset: Asset{ID: "photo", Tags: []string{"active"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.db.Update(func(tx *bolt.Tx) error {
		vocab := tx.Bucket([]byte("vocabulary"))
		for _, key := range []string{"tag:active", "tag:obsolete", "category:Travel"} {
			if err := vocab.Put([]byte(key), []byte{1}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = OpenStore(dir, "local")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	item, err := store.Get("photo")
	if err != nil || !slices.Equal(item.Tags, []string{"active"}) {
		t.Fatalf("item tags after upgrade: %v, %v", item.Tags, err)
	}
	var keys []string
	if err := store.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("vocabulary")).ForEach(func(k, _ []byte) error {
			keys = append(keys, string(k))
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{"category:Travel"}) {
		t.Fatalf("unexpected label history after upgrade: %v", keys)
	}
}
