package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
)

func TestDomainExistsError(t *testing.T) {
	seen := domainExistsError("menu.example.com", "alice", true)
	hidden := domainExistsError("menu.example.com", "alice", false)
	for _, err := range []error{seen, hidden} {
		if !errors.Is(err, ErrDomainExists) || !strings.Contains(err.Error(), "menu.example.com") {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if !strings.Contains(seen.Error(), "alice") {
		t.Errorf("the owner must be told which account holds it: %v", seen)
	}
	if strings.Contains(hidden.Error(), "alice") {
		t.Errorf("another tenant's account name leaked: %v", hidden)
	}
}

// A duplicate must be refused before Create rewrites the live site's config.
func TestDomainCreateRefusesDuplicate(t *testing.T) {
	db, done := mongoTestDB(t)
	defer done()
	ctx := context.Background()
	for _, u := range []string{"alice", "bob"} {
		if _, err := db.Collection(database.ColUsers).InsertOne(ctx, bson.M{"username": u, "email": u + "@example.com"}); err != nil {
			t.Skipf("local mongo not writable: %v", err)
		}
	}
	if _, err := db.Collection(database.ColDomains).InsertOne(ctx, bson.M{"domain": "menu.example.com", "user": "alice"}); err != nil {
		t.Fatal(err)
	}
	s := &DomainService{db: db}
	_, err := s.Create(ctx, &models.CreateDomainRequest{Domain: " Menu.Example.com ", User: "bob", PHPVersion: "8.2"})
	if !errors.Is(err, ErrDomainExists) || !strings.Contains(err.Error(), "alice") {
		t.Fatalf("err = %v", err)
	}
	if err := s.ensureDomainNotTaken(ctx, "free.example.com"); err != nil {
		t.Errorf("a free name was refused: %v", err)
	}
	if n, _ := db.Collection(database.ColDomains).CountDocuments(ctx, bson.M{}); n != 1 {
		t.Errorf("domains = %d, want 1", n)
	}
}
