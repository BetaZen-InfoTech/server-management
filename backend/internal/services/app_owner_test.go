package services

import (
	"context"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A tenant must not reach another tenant's app through any by-name method, and
// must not be able to tell such an app from one that does not exist.
func TestAppsAreTenantIsolated(t *testing.T) {
	db, done := mongoTestDB(t)
	defer done()
	ctx := context.Background()
	a, b := primitive.NewObjectID(), primitive.NewObjectID()
	for id, name := range map[primitive.ObjectID]string{a: "alice", b: "bobby"} {
		if _, err := db.Collection(database.ColUsers).InsertOne(ctx, bson.M{"_id": id, "username": name, "tenant_id": id, "role": "vendor_admin"}); err != nil {
			t.Skipf("local mongo not writable: %v", err)
		}
	}
	if _, err := db.Collection(database.ColApps).InsertOne(ctx, bson.M{"name": "shop", "user": "alice"}); err != nil {
		t.Fatal(err)
	}
	s := &AppService{db: db}
	as := func(id primitive.ObjectID) context.Context {
		return WithCallerScope(ctx, &CallerScope{Role: "vendor_admin", TenantHex: id.Hex(), UserHex: id.Hex()})
	}
	if _, err := s.ownedApp(as(a), "shop"); err != nil {
		t.Errorf("the owner was refused: %v", err)
	}
	if _, err := s.ownedApp(ctx, "shop"); err != nil {
		t.Errorf("an internal call was refused: %v", err)
	}
	bob := as(b)
	calls := map[string]func(name string) error{
		"GetByName":      func(n string) error { _, err := s.GetByName(bob, n); return err },
		"Action":         func(n string) error { return s.Action(bob, n, "stop") },
		"GetLogs":        func(n string) error { _, err := s.GetLogs(bob, n, 10); return err },
		"Backup":         func(n string) error { _, err := s.Backup(bob, n); return err },
		"ListBackups":    func(n string) error { _, err := s.ListBackups(bob, n); return err },
		"Delete":         func(n string) error { return s.Delete(bob, n) },
		"UpdateEnv":      func(n string) error { return s.UpdateEnv(bob, n, nil, false) },
		"EnableWebhook":  func(n string) error { _, _, err := s.EnableWebhook(bob, n); return err },
		"DisableWebhook": func(n string) error { return s.DisableWebhook(bob, n) },
	}
	for name, call := range calls {
		err := call("shop")
		if err == nil || !strings.HasSuffix(err.Error(), `app "shop" not found`) {
			t.Errorf("%s on another tenant's app: %v", name, err)
		}
		if err := call("nope"); err == nil || !strings.HasSuffix(err.Error(), `app "nope" not found`) {
			t.Errorf("%s on a missing app: %v", name, err)
		}
	}
	if n, _ := db.Collection(database.ColApps).CountDocuments(ctx, bson.M{"name": "shop"}); n != 1 {
		t.Error("the app was changed")
	}
}
