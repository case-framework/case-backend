package apihandlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/case-framework/case-backend/pkg/db"
	muDB "github.com/case-framework/case-backend/pkg/db/management-user"
	jwthandling "github.com/case-framework/case-backend/pkg/jwt-handling"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestGetRenewTokenResponses(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	prefix := "renew_mgmt_http_test_" + primitive.NewObjectID().Hex()
	service, err := muDB.NewManagementUserDBService(db.DBConfig{URI: uri, Timeout: 5, DBNamePrefix: prefix, InstanceIDs: []string{"test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.DBClient.Database(prefix + "test_users").Drop(ctx)
		_ = service.DBClient.Disconnect(ctx)
	})
	disconnected, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	if err = disconnected.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}

	userID := primitive.NewObjectID().Hex()
	session, err := service.CreateSession("test", userID, "renew-token")
	if err != nil {
		t.Fatal(err)
	}
	otherSession, err := service.CreateSession("test", primitive.NewObjectID().Hex(), "other-renew-token")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, sessionID string
		dbError         bool
		status          int
		key, message    string
	}{
		{"own session", session.ID.Hex(), false, http.StatusOK, "renewToken", "renew-token"},
		{"unknown session", primitive.NewObjectID().Hex(), false, http.StatusUnauthorized, "error", "invalid session"},
		{"malformed session ID", "not-an-object-id", false, http.StatusUnauthorized, "error", "invalid session"},
		{"24-character non-hex session ID", "0123456789abcdef0123456g", false, http.StatusUnauthorized, "error", "invalid session"},
		{"other user's session", otherSession.ID.Hex(), false, http.StatusForbidden, "error", "user not allowed to get renew token"},
		{"db error", session.ID.Hex(), true, http.StatusInternalServerError, "error", "could not get session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &HttpEndpoints{muDBConn: service}
			if tc.dbError {
				h.muDBConn = &muDB.ManagementUserDBService{DBClient: disconnected, InstanceIDs: []string{"test"}}
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Set("validatedToken", &jwthandling.ManagementUserClaims{InstanceID: "test", RegisteredClaims: jwt.RegisteredClaims{Subject: userID}})
			c.Params = gin.Params{{Key: "sessionID", Value: tc.sessionID}}
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/auth/renew-token/"+tc.sessionID, nil)
			h.getRenewToken(c)
			if recorder.Code != tc.status {
				t.Fatalf("status %d; body: %s", recorder.Code, recorder.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body[tc.key] != tc.message {
				t.Fatalf("unexpected response %s", recorder.Body.String())
			}
		})
	}
}
