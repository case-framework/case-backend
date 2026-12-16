package participantuser

import (
	"context"
	"os"
	"testing"
	"time"

	umUtils "github.com/case-framework/case-backend/pkg/user-management/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestSaveFailedLoginAttempt(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI for MongoDB integration tests")
	}
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetServerSelectionTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(ctx) })
	if err = client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	service := &ParticipantUserDBService{DBClient: client, timeout: 5, DBNamePrefix: "login_test_" + primitive.NewObjectID().Hex(), InstanceIDs: []string{"test"}}
	t.Cleanup(func() { _ = client.Database(service.getDBName("test")).Drop(ctx) })
	users := service.collectionParticipantUsers("test")
	const allowedAttempts = 10
	for _, tc := range []struct {
		name     string
		update   bson.M
		history  []int64
		failures int
	}{
		{"new account", nil, nil, allowedAttempts + 1},
		{"missing field", bson.M{"$unset": bson.M{"account.failedLoginAttempts": ""}}, nil, 1},
		{"existing array", nil, []int64{100, 200}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := umUtils.InitNewEmailUser(primitive.NewObjectID().Hex()+"@example.com", "unused", "en")
			if tc.history != nil {
				user.Account.FailedLoginAttempts = tc.history
			}
			id, err := service.AddUser("test", user)
			if err != nil {
				t.Fatal(err)
			}
			filter := bson.M{"account.accountID": user.Account.AccountID}
			if tc.update != nil {
				if _, err := users.UpdateOne(ctx, filter, tc.update); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now().Unix()
			for i := 1; i <= tc.failures; i++ {
				if err := service.SaveFailedLoginAttempt("test", id); err != nil {
					t.Fatal(err)
				}
				stored, err := service.GetUser("test", id)
				if err != nil {
					t.Fatal(err)
				}
				attempts := stored.Account.FailedLoginAttempts
				if len(attempts) != len(tc.history)+i {
					t.Fatalf("after %d failures got %v", i, attempts)
				}
				if umUtils.HasMoreAttemptsRecently(attempts, allowedAttempts, 5*60) != (i > allowedAttempts) {
					t.Fatalf("unexpected limit result after %d failures", i)
				}
			}
			raw, err := users.FindOne(ctx, filter).Raw()
			if err != nil {
				t.Fatal(err)
			}
			values, err := raw.Lookup("account", "failedLoginAttempts").Array().Values()
			if err != nil {
				t.Fatal(err)
			}
			for i, v := range values {
				ts := v.Int64()
				if i < len(tc.history) {
					if ts != tc.history[i] {
						t.Fatalf("history changed at %d: %d", i, ts)
					}
				} else if ts < start || ts > time.Now().Unix() {
					t.Fatalf("invalid timestamp %d", ts)
				}
			}
		})
	}
}
