package usermanagement

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/case-framework/case-backend/pkg/db"
	userDB "github.com/case-framework/case-backend/pkg/db/participant-user"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestVerifyOTPErrors(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	prefix := "verify_otp_test_" + primitive.NewObjectID().Hex()
	service, err := userDB.NewParticipantUserDBService(db.DBConfig{URI: uri, Timeout: 5, DBNamePrefix: prefix, InstanceIDs: []string{"test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.DBClient.Database(prefix + "test_users").Drop(ctx)
		_ = service.DBClient.Disconnect(ctx)
		Init(nil, nil)
	})
	disconnected, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	if err = disconnected.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}

	userID := primitive.NewObjectID().Hex()
	if _, err = service.DBClient.Database(prefix+"test_users").Collection("otps").InsertMany(ctx, []any{
		bson.M{"userID": userID, "code": "111111", "type": "email", "createdAt": time.Now()},
		bson.M{"userID": userID, "code": "222222", "type": "email", "createdAt": time.Now().Add(-(userDB.OTP_TTL + 60) * time.Second)},
	}); err != nil {
		t.Fatal(err)
	}

	Init(service, nil)
	if _, err := VerifyOTP("test", userID, "111111"); err != nil {
		t.Fatalf("valid code rejected: %v", err)
	}
	for name, code := range map[string]string{"used": "111111", "unknown": "333333", "expired": "222222"} {
		if _, err := VerifyOTP("test", userID, code); !errors.Is(err, ErrInvalidOTP) {
			t.Fatalf("%s code: got %v, want ErrInvalidOTP", name, err)
		}
	}

	Init(&userDB.ParticipantUserDBService{DBClient: disconnected, InstanceIDs: []string{"test"}}, nil)
	if _, err := VerifyOTP("test", userID, "111111"); err == nil || errors.Is(err, ErrInvalidOTP) {
		t.Fatalf("db error: got %v, want a non-validation error", err)
	}
}
