package apihandlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/case-framework/case-backend/pkg/db"
	globalinfos "github.com/case-framework/case-backend/pkg/db/global-infos"
	participantuser "github.com/case-framework/case-backend/pkg/db/participant-user"
	jwthandling "github.com/case-framework/case-backend/pkg/jwt-handling"
	usermanagement "github.com/case-framework/case-backend/pkg/user-management"
	userTypes "github.com/case-framework/case-backend/pkg/user-management/types"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func TestRefreshTokenResponses(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	prefix := "renew_http_test_" + primitive.NewObjectID().Hex()
	service, err := participantuser.NewParticipantUserDBService(db.DBConfig{URI: uri, Timeout: 5, DBNamePrefix: prefix, InstanceIDs: []string{"test", "dberror"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.DBClient.Database(prefix + "test_users").Drop(ctx)
		_ = service.DBClient.Database(prefix + "dberror_users").Drop(ctx)
		_ = service.DBClient.Disconnect(ctx)
	})

	// Every update of a renew token in this instance fails document validation:
	// a real DB error that must still be answered with 500.
	if err = service.DBClient.Database(prefix+"dberror_users").RunCommand(ctx, bson.D{
		{Key: "create", Value: "renewTokens"},
		{Key: "validator", Value: bson.M{"nextToken": bson.M{"$exists": false}}},
	}).Err(); err != nil {
		t.Fatal(err)
	}

	userID := primitive.NewObjectID()
	for _, instanceID := range []string{"test", "dberror"} {
		if _, err = service.DBClient.Database(prefix+instanceID+"_users").Collection("users").InsertOne(ctx, bson.M{"_id": userID, "account": bson.M{"accountID": "user@example.com"}}); err != nil {
			t.Fatal(err)
		}
	}
	renewTokens := service.DBClient.Database(prefix + "test_users").Collection("renewTokens")
	if _, err = renewTokens.InsertMany(ctx, []any{
		bson.M{"userID": userID.Hex(), "renewToken": "valid", "expiresAt": time.Now().Add(time.Hour)},
		bson.M{"userID": userID.Hex(), "renewToken": "expired", "expiresAt": time.Now().Add(-time.Minute)},
		// already used, and its grace period is over
		bson.M{"userID": userID.Hex(), "renewToken": "reused", "nextToken": "next", "expiresAt": time.Now().Add(-time.Second)},
		bson.M{"userID": primitive.NewObjectID().Hex(), "renewToken": "other-user", "expiresAt": time.Now().Add(time.Hour)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.DBClient.Database(prefix+"dberror_users").Collection("renewTokens").InsertOne(ctx, bson.M{"userID": userID.Hex(), "renewToken": "valid", "expiresAt": time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	h := &HttpEndpoints{userDBConn: service, tokenSignKey: "test-sign-key", ttls: TTLs{AccessToken: time.Minute}}
	for _, tc := range []struct {
		name, instanceID, renewToken string
		status                       int
		message                      string
	}{
		{"valid", "test", "valid", http.StatusOK, ""},
		{"unknown", "test", "unknown", http.StatusUnauthorized, "invalid token"},
		{"expired", "test", "expired", http.StatusUnauthorized, "invalid token"},
		{"reused after grace period", "test", "reused", http.StatusUnauthorized, "invalid token"},
		{"other user's token", "test", "other-user", http.StatusUnauthorized, "invalid token"},
		{"db error", "dberror", "valid", http.StatusInternalServerError, "internal server error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Set("validatedToken", &jwthandling.ParticipantUserClaims{InstanceID: tc.instanceID, RegisteredClaims: jwt.RegisteredClaims{Subject: userID.Hex()}})
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/auth/token/renew", strings.NewReader(`{"refreshToken":"`+tc.renewToken+`"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			h.refreshToken(c)
			if recorder.Code != tc.status {
				t.Fatalf("status %d; body: %s", recorder.Code, recorder.Body.String())
			}
			if tc.status == http.StatusOK {
				var body struct {
					Token struct {
						RefreshToken string `json:"refreshToken"`
					} `json:"token"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Token.RefreshToken == "" || body.Token.RefreshToken == tc.renewToken {
					t.Fatalf("unexpected response %s", recorder.Body.String())
				}
				return
			}
			var body map[string]string
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != tc.message {
				t.Fatalf("unexpected response %s", recorder.Body.String())
			}
		})
	}
}

func TestUserLookupResponses(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	prefix := "user_lookup_http_test_" + primitive.NewObjectID().Hex()
	service, err := participantuser.NewParticipantUserDBService(db.DBConfig{URI: uri, Timeout: 5, DBNamePrefix: prefix, InstanceIDs: []string{"test"}})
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

	for _, endpoint := range []struct {
		name, payload string
		handler       func(h *HttpEndpoints) gin.HandlerFunc
	}{
		{"refreshToken", `{"refreshToken":"token"}`, func(h *HttpEndpoints) gin.HandlerFunc { return h.refreshToken }},
		{"validateToken", `{}`, func(h *HttpEndpoints) gin.HandlerFunc { return h.validateToken }},
		{"resendEmailVerification", `{"email":"user@example.com"}`, func(h *HttpEndpoints) gin.HandlerFunc { return h.resendEmailVerification }},
	} {
		for _, tc := range []struct {
			name    string
			dbError bool
			status  int
			message string
		}{
			{"deleted user", false, http.StatusUnauthorized, "invalid token"},
			{"db error", true, http.StatusInternalServerError, "internal server error"},
		} {
			t.Run(endpoint.name+"/"+tc.name, func(t *testing.T) {
				h := &HttpEndpoints{userDBConn: service}
				if tc.dbError {
					h.userDBConn = &participantuser.ParticipantUserDBService{DBClient: disconnected, InstanceIDs: []string{"test"}}
				}
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Set("validatedToken", &jwthandling.ParticipantUserClaims{InstanceID: "test", RegisteredClaims: jwt.RegisteredClaims{Subject: primitive.NewObjectID().Hex()}})
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/auth/"+endpoint.name, strings.NewReader(endpoint.payload))
				c.Request.Header.Set("Content-Type", "application/json")
				endpoint.handler(h)(c)
				if recorder.Code != tc.status {
					t.Fatalf("status %d; body: %s", recorder.Code, recorder.Body.String())
				}
				var body map[string]string
				if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != tc.message {
					t.Fatalf("unexpected response %s", recorder.Body.String())
				}
			})
		}
	}
}

func TestTempTokenValidationErrors(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	prefix := "temptoken_http_test_" + primitive.NewObjectID().Hex()
	service, err := globalinfos.NewGlobalInfosDBService(db.DBConfig{URI: uri, Timeout: 5, DBNamePrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.DBClient.Database(prefix + "global-infos").Drop(ctx)
		_ = service.DBClient.Disconnect(ctx)
	})
	disconnected, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	if err = disconnected.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}

	valid, err := service.AddTempToken(userTypes.TempToken{Purpose: userTypes.TOKEN_PURPOSE_SURVEY_LOGIN, Expiration: time.Now().Add(time.Hour), InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	expired, err := service.AddTempToken(userTypes.TempToken{Purpose: userTypes.TOKEN_PURPOSE_SURVEY_LOGIN, Expiration: time.Now().Add(-time.Minute), InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	otherPurpose, err := service.AddTempToken(userTypes.TempToken{Purpose: userTypes.TOKEN_PURPOSE_PASSWORD_RESET, Expiration: time.Now().Add(time.Hour), InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}

	purposes := []string{userTypes.TOKEN_PURPOSE_SURVEY_LOGIN}
	h := &HttpEndpoints{globalInfosDBConn: service}
	if _, err := h.validateTempToken(valid, purposes); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	for name, token := range map[string]string{"unknown": "unknown", "expired": expired, "wrong purpose": otherPurpose} {
		if _, err := h.validateTempToken(token, purposes); !errors.Is(err, errInvalidTempToken) {
			t.Fatalf("%s token: got %v, want errInvalidTempToken", name, err)
		}
	}

	h.globalInfosDBConn = &globalinfos.GlobalInfosDBService{DBClient: disconnected}
	if _, err := h.validateTempToken(valid, purposes); err == nil || errors.Is(err, errInvalidTempToken) {
		t.Fatalf("db error: got %v, want a non-validation error", err)
	}

	// a DB failure while validating the temp token must not look like a bad token
	for _, tc := range []struct {
		name, token string
		dbError     bool
		status      int
		message     string
	}{
		{"unknown token", "unknown", false, http.StatusBadRequest, "invalid token"},
		{"db error", valid, true, http.StatusInternalServerError, "internal server error"},
	} {
		t.Run("loginWithTempToken/"+tc.name, func(t *testing.T) {
			h := &HttpEndpoints{globalInfosDBConn: service}
			if tc.dbError {
				h.globalInfosDBConn = &globalinfos.GlobalInfosDBService{DBClient: disconnected}
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/auth/login-with-temptoken", strings.NewReader(`{"tempToken":"`+tc.token+`","password":"secret"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			h.loginWithTempToken(c)
			if recorder.Code != tc.status {
				t.Fatalf("status %d; body: %s", recorder.Code, recorder.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != tc.message {
				t.Fatalf("unexpected response %s", recorder.Body.String())
			}
		})
	}
}

func TestVerifyOTPDatabaseError(t *testing.T) {
	uri := os.Getenv("CASE_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("set CASE_TEST_MONGO_URI to run MongoDB integration tests")
	}
	ctx := context.Background()
	disconnected, err := mongo.Connect(ctx, options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	if err = disconnected.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	userDBConn := &participantuser.ParticipantUserDBService{DBClient: disconnected, InstanceIDs: []string{"test"}}
	usermanagement.Init(userDBConn, nil)
	t.Cleanup(func() { usermanagement.Init(nil, nil) })

	h := &HttpEndpoints{userDBConn: userDBConn}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Set("validatedToken", &jwthandling.ParticipantUserClaims{InstanceID: "test", RegisteredClaims: jwt.RegisteredClaims{Subject: primitive.NewObjectID().Hex()}})
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/auth/otp/verify", strings.NewReader(`{"code":"123456"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	h.verifyOTP(c)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status %d; body: %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || len(body) != 1 || body["error"] != "internal server error" {
		t.Fatalf("unexpected response %s", recorder.Body.String())
	}
}
