package gormdovela_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/LautaroTiamat/dovela/contrib/gormdovela"
)

type repoItem struct {
	ID   int64
	Code string `gorm:"uniqueIndex"`
}

var (
	errMissing   = errors.New("missing")
	errDuplicate = errors.New("duplicate")
)

func TestRepositoryHelpers(t *testing.T) {
	db, err := gormdovela.Open(context.Background(), sqlite.Open(filepath.Join(t.TempDir(), "r.db")), gormdovela.Settings{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gormdovela.Close(db)
	if err := db.AutoMigrate(&repoItem{}); err != nil {
		t.Fatal(err)
	}
	it := repoItem{Code: "A"}
	if err := gormdovela.Applied(db.Create(&it), nil, errDuplicate); err != nil || it.ID == 0 {
		t.Fatalf("create: %v %+v", err, it)
	}
	if err := gormdovela.Applied(db.Create(&repoItem{Code: "A"}), nil, errDuplicate); !errors.Is(err, errDuplicate) {
		t.Errorf("a unique-key violation is the domain error: %v", err)
	}
	got, err := gormdovela.Get[repoItem](db.Where("id = ?", it.ID), errMissing)
	if err != nil || got.Code != "A" {
		t.Errorf("get: %+v %v", got, err)
	}
	if _, err := gormdovela.Get[repoItem](db.Where("id = ?", 999), errMissing); !errors.Is(err, errMissing) {
		t.Errorf("a missing row is the domain error: %v", err)
	}
	if _, err := gormdovela.Get[repoItem](db.Where("id = ?", 999), nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("without a domain error the row error is kept: %v", err)
	}
	if err := gormdovela.Applied(db.Model(&repoItem{}).Where("id = ?", it.ID).Update("code", "B"), errMissing, errDuplicate); err != nil {
		t.Errorf("update: %v", err)
	}
	if err := gormdovela.Applied(db.Model(&repoItem{}).Where("id = ?", 999).Update("code", "C"), errMissing, nil); !errors.Is(err, errMissing) {
		t.Errorf("no row affected is the domain error: %v", err)
	}
	if err := gormdovela.Applied(db.Model(&repoItem{}).Where("id = ?", 999).Update("code", "C"), nil, nil); err != nil {
		t.Errorf("without a domain error no row affected is fine: %v", err)
	}
	if err := gormdovela.Applied(db.Delete(&repoItem{}, it.ID), errMissing, nil); err != nil {
		t.Errorf("delete: %v", err)
	}
	if err := gormdovela.Applied(db.Delete(&repoItem{}, it.ID), errMissing, nil); !errors.Is(err, errMissing) {
		t.Errorf("deleting twice: %v", err)
	}
	if err := gormdovela.Applied(db.Table("nope").Where("x = 1").Delete(&repoItem{}), errMissing, errDuplicate); err == nil || errors.Is(err, errMissing) {
		t.Errorf("a failing statement keeps its error: %v", err)
	}
}
