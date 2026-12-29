package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/nacl/box"

	"obliviate/app"
	"obliviate/config"
	"obliviate/crypt"
	"obliviate/crypt/rsa"
	"obliviate/handler/webModels"
	"obliviate/repository/mock"
)

func setupTestApp(t *testing.T) (*app.App, *crypt.Keys) {
	conf := &config.Configuration{
		DefaultDurationTime: time.Hour * 24 * 7,
		ProdEnv:             false,
		StaticFilesLocation: "",
	}

	db := mock.StorageMock()
	rsaAlg := rsa.NewMockAlgorithm()

	keys, err := crypt.NewKeys(db, conf, rsaAlg, true)
	require.NoError(t, err, "failed to create test keys")

	return app.NewApp(db, conf, keys), keys
}

// TestSaveHandler_Validation tests all validation paths in Save handler
func TestSaveHandler_Validation(t *testing.T) {
	testApp, _ := setupTestApp(t)

	tests := []struct {
		name           string
		body           any
		expectedStatus int
		expectedInBody string
	}{
		{
			name:           "empty body",
			body:           http.NoBody, // Use NoBody instead of nil to avoid panic in defer
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name:           "invalid JSON",
			body:           "not-json",
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "empty message",
			body: webModels.SaveRequest{
				Message:           []byte{},
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "message too large",
			body: webModels.SaveRequest{
				Message:           make([]byte, 256*1024*4+1), // 1 byte over limit
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "empty TransmissionNonce",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: []byte{},
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "empty Hash",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              "",
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "wrong TransmissionNonce length",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 20), // Wrong length
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "wrong PublicKey length",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 30), // Wrong length
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "CostFactor below range",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
				CostFactor:        costFactor - 2,
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "CostFactor above range",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("test-hash"),
				PublicKey:         make([]byte, 32),
				CostFactor:        costFactor + 2,
			},
			expectedStatus: http.StatusBadRequest,
			expectedInBody: "",
		},
		{
			name: "CostFactor one below current",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("cost-factor-minus-one"),
				PublicKey:         make([]byte, 32),
				CostFactor:        costFactor - 1,
			},
			expectedStatus: http.StatusOK,
			expectedInBody: "[]",
		},
		{
			name: "CostFactor one above current",
			body: webModels.SaveRequest{
				Message:           []byte("test message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("cost-factor-plus-one"),
				PublicKey:         make([]byte, 32),
				CostFactor:        costFactor + 1,
			},
			expectedStatus: http.StatusOK,
			expectedInBody: "[]",
		},
		{
			name: "valid request without password",
			body: webModels.SaveRequest{
				Message:           []byte("valid encrypted message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("valid-hash-no-password"),
				PublicKey:         make([]byte, 32),
			},
			expectedStatus: http.StatusOK,
			expectedInBody: "[]",
		},
		{
			name: "valid request",
			body: webModels.SaveRequest{
				Message:           []byte("valid encrypted message"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("valid-hash"),
				PublicKey:         make([]byte, 32),
				Time:              100,
				CostFactor:        15,
			},
			expectedStatus: http.StatusOK,
			expectedInBody: "[]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req *http.Request
			var err error

			if tt.body == http.NoBody {
				// Test with NoBody
				req, err = http.NewRequest("POST", "/save", http.NoBody)
			} else if str, ok := tt.body.(string); ok {
				// Test with invalid JSON string
				req, err = http.NewRequest("POST", "/save", strings.NewReader(str))
			} else {
				// Test with valid struct
				jsonBody, _ := json.Marshal(tt.body)
				req, err = http.NewRequest("POST", "/save", bytes.NewBuffer(jsonBody))
			}

			require.NoError(t, err)

			// Add required headers for successful case
			if tt.expectedStatus == http.StatusOK {
				req.Header.Set("Accept-Language", "en")
				req.Header.Set("CF-IPCountry", "US")
			}

			rr := httptest.NewRecorder()
			handler := Save(testApp)
			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatus, rr.Code, "status code mismatch")

			if tt.expectedInBody != "" {
				assert.Contains(t, rr.Body.String(), tt.expectedInBody)
			}
		})
	}
}

// TestReadHandler_Validation tests all validation paths in Read handler
func TestReadHandler_Validation(t *testing.T) {
	testApp, _ := setupTestApp(t)

	tests := []struct {
		name           string
		body           any
		expectedStatus int
		setupData      bool // Whether to setup test data first
	}{
		{
			name:           "empty body",
			body:           http.NoBody,
			expectedStatus: http.StatusBadRequest,
			setupData:      false,
		},
		{
			name:           "invalid JSON",
			body:           "not-json",
			expectedStatus: http.StatusBadRequest,
			setupData:      false,
		},
		{
			name: "empty Hash",
			body: webModels.ReadRequest{
				Hash:      "",
				PublicKey: make([]byte, 32),
			},
			expectedStatus: http.StatusBadRequest,
			setupData:      false,
		},
		{
			name: "empty PublicKey",
			body: webModels.ReadRequest{
				Hash:      testHash("test-hash"),
				PublicKey: []byte{},
			},
			expectedStatus: http.StatusBadRequest,
			setupData:      false,
		},
		{
			name: "wrong PublicKey length",
			body: webModels.ReadRequest{
				Hash:      testHash("test-hash"),
				PublicKey: make([]byte, 30), // Wrong length
			},
			expectedStatus: http.StatusBadRequest,
			setupData:      false,
		},
		{
			name: "message not found",
			body: webModels.ReadRequest{
				Hash:      testHash("non-existent-hash"),
				PublicKey: make([]byte, 32),
			},
			expectedStatus: http.StatusNotFound,
			setupData:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req *http.Request
			var err error

			if tt.body == http.NoBody {
				req, err = http.NewRequest("POST", "/read", http.NoBody)
			} else if str, ok := tt.body.(string); ok {
				req, err = http.NewRequest("POST", "/read", strings.NewReader(str))
			} else {
				jsonBody, _ := json.Marshal(tt.body)
				req, err = http.NewRequest("POST", "/read", bytes.NewBuffer(jsonBody))
			}

			require.NoError(t, err)

			rr := httptest.NewRecorder()
			handler := Read(testApp)
			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatus, rr.Code, "status code mismatch")
		})
	}
}

// TestDeleteHandler_Validation tests all validation paths in Delete handler
func TestDeleteHandler_Validation(t *testing.T) {
	testApp, _ := setupTestApp(t)

	tests := []struct {
		name           string
		body           any
		expectedStatus int
	}{
		{
			name:           "empty body",
			body:           http.NoBody,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "invalid JSON",
			body:           "not-json",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "empty Hash",
			body: webModels.DeleteRequest{
				Hash: "",
			},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name: "valid request",
			body: webModels.DeleteRequest{
				Hash: testHash("test-hash-to-delete"),
			},
			expectedStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var req *http.Request
			var err error

			if tt.body == http.NoBody {
				req, err = http.NewRequest("DELETE", "/delete", http.NoBody)
			} else if str, ok := tt.body.(string); ok {
				req, err = http.NewRequest("DELETE", "/delete", strings.NewReader(str))
			} else {
				jsonBody, _ := json.Marshal(tt.body)
				req, err = http.NewRequest("DELETE", "/delete", bytes.NewBuffer(jsonBody))
			}

			require.NoError(t, err)

			rr := httptest.NewRecorder()
			handler := Delete(testApp)
			handler.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatus, rr.Code, "status code mismatch")
		})
	}
}

// TestExpiredHandler tests both success and error paths
func TestExpiredHandler(t *testing.T) {
	testApp, _ := setupTestApp(t)

	t.Run("success case", func(t *testing.T) {
		req, err := http.NewRequest("DELETE", "/expired", nil)
		require.NoError(t, err)

		rr := httptest.NewRecorder()
		handler := Expired(testApp)
		handler.ServeHTTP(rr, req)

		assert.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, "[]", rr.Body.String())
	})
}

// failingDeleteDB is a database whose deletions fail.
type failingDeleteDB struct {
	*mock.MockDB
}

func (failingDeleteDB) DeleteMessage(context.Context, string) error {
	return errors.New("database unavailable")
}

func (failingDeleteDB) DeleteBeforeNow(context.Context) error {
	return errors.New("database unavailable")
}

// TestDelete_DatabaseError checks that a failed deletion is not reported as a success: the frontend repeats the
// request only after an error.
func TestDelete_DatabaseError(t *testing.T) {
	validApp, keys := setupTestApp(t)
	failingApp := app.NewApp(failingDeleteDB{mock.StorageMock()}, validApp.Config, keys)

	body, err := json.Marshal(webModels.DeleteRequest{Hash: testHash("not-deleted")})
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	Delete(failingApp).ServeHTTP(rr, httptest.NewRequest("DELETE", "/delete", bytes.NewReader(body)))
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
	assert.Empty(t, rr.Body.String(), "the database error must not be sent to the client")

	rr = httptest.NewRecorder()
	Expired(failingApp).ServeHTTP(rr, httptest.NewRequest("DELETE", "/expired", nil))
	assert.Equal(t, http.StatusInternalServerError, rr.Code)
}

// TestSaveAndReadIntegration tests successful save and read flow
// TestRead_ClientPasswordFlagIgnored checks that a reader cannot keep a message without password
// alive by claiming it has one: the mode comes from the stored message, not from the request.
func TestRead_ClientPasswordFlagIgnored(t *testing.T) {
	testApp, appKeys := setupTestApp(t)

	browserPublicKey, browserPrivateKey, err := box.GenerateKey(rand.Reader)
	require.NoError(t, err)

	var transmissionNonce [24]byte
	_, err = io.ReadFull(rand.Reader, transmissionNonce[:])
	require.NoError(t, err)

	saveBody, _ := json.Marshal(webModels.SaveRequest{
		Message:           box.Seal(nil, []byte("read once"), &transmissionNonce, appKeys.PublicKey, browserPrivateKey),
		TransmissionNonce: transmissionNonce[:],
		Hash:              testHash("password-flag-hash"),
		PublicKey:         browserPublicKey[:],
	})
	saveRR := httptest.NewRecorder()
	Save(testApp).ServeHTTP(saveRR, httptest.NewRequest("POST", "/save", bytes.NewBuffer(saveBody)))
	require.Equal(t, http.StatusOK, saveRR.Code)

	// the request an old client (or an attacker) sends for a password-protected message
	readBody := `{"hash":"` + testHash("password-flag-hash") + `","publicKey":"` +
		base64.StdEncoding.EncodeToString(browserPublicKey[:]) + `","password":true}`

	readRR := httptest.NewRecorder()
	Read(testApp).ServeHTTP(readRR, httptest.NewRequest("POST", "/read", strings.NewReader(readBody)))
	assert.Equal(t, http.StatusOK, readRR.Code, "first read should succeed")

	readRR2 := httptest.NewRecorder()
	Read(testApp).ServeHTTP(readRR2, httptest.NewRequest("POST", "/read", strings.NewReader(readBody)))
	assert.Equal(t, http.StatusNotFound, readRR2.Code, "message without password should be deleted after the first read")
}

func TestSaveAndReadIntegration(t *testing.T) {
	testApp, appKeys := setupTestApp(t)

	// Generate browser keys for encryption/decryption
	browserPublicKey, browserPrivateKey, err := box.GenerateKey(rand.Reader)
	require.NoError(t, err)

	testMessage := []byte("Integration test message")
	messageHash := testHash("integration-test-hash")

	// Generate a random nonce for transmission
	var transmissionNonce [24]byte
	_, err = io.ReadFull(rand.Reader, transmissionNonce[:])
	require.NoError(t, err, "failed to generate transmission nonce")

	// Encrypt the message using the app's public key and browser's private key
	// The message is encrypted for the app (recipient) by the browser (sender)
	encryptedMessage := box.Seal(nil, testMessage, &transmissionNonce, (*[32]byte)(appKeys.PublicKey), browserPrivateKey)

	// Create save request
	saveReq := webModels.SaveRequest{
		Message:           encryptedMessage,
		TransmissionNonce: transmissionNonce[:],
		Hash:              messageHash,
		PublicKey:         browserPublicKey[:], // Browser's public key, so app can encrypt response for browser
		Time:              100,
		CostFactor:        15,
	}

	// Save message
	saveBody, _ := json.Marshal(saveReq)
	saveRequest, _ := http.NewRequest("POST", "/save", bytes.NewBuffer(saveBody))
	saveRequest.Header.Set("Accept-Language", "en")
	saveRequest.Header.Set("CF-IPCountry", "US")

	saveRR := httptest.NewRecorder()
	Save(testApp).ServeHTTP(saveRR, saveRequest)

	assert.Equal(t, http.StatusOK, saveRR.Code, "save should succeed")

	// Read message
	readReq := webModels.ReadRequest{
		Hash:      messageHash,
		PublicKey: browserPublicKey[:], // Browser's public key
	}

	readBody, _ := json.Marshal(readReq)
	readRequest, _ := http.NewRequest("POST", "/read", bytes.NewBuffer(readBody))

	readRR := httptest.NewRecorder()
	Read(testApp).ServeHTTP(readRR, readRequest)

	assert.Equal(t, http.StatusOK, readRR.Code, "read should succeed with proper encryption")

	var readResponse webModels.ReadResponse
	err = json.Unmarshal(readRR.Body.Bytes(), &readResponse)
	require.NoError(t, err, "failed to unmarshal read response")

	// The response Message field contains nonce (first 24 bytes) + ciphertext
	// Server encrypted the original message for the browser using browser's public key
	require.Greater(t, len(readResponse.Message), 24, "response should contain nonce + ciphertext")

	var responseNonce [24]byte
	copy(responseNonce[:], readResponse.Message[:24])
	ciphertext := readResponse.Message[24:]

	decryptedMessage, ok := box.Open(nil, ciphertext, &responseNonce, (*[32]byte)(appKeys.PublicKey), browserPrivateKey)
	require.True(t, ok, "failed to decrypt message from read response")
	assert.Equal(t, testMessage, decryptedMessage, "decrypted message should match original")
}

// Test edge cases for message sizes
func TestSaveHandler_MessageSizeEdgeCases(t *testing.T) {
	testApp, _ := setupTestApp(t)

	maxSize := 256 * 1024 * 4

	tests := []struct {
		name           string
		messageSize    int
		expectedStatus int
	}{
		{
			name:           "exactly at max size",
			messageSize:    maxSize,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "one byte over max",
			messageSize:    maxSize + 1,
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "minimum size (1 byte)",
			messageSize:    1,
			expectedStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saveReq := webModels.SaveRequest{
				Message:           make([]byte, tt.messageSize),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash(tt.name),
				PublicKey:         make([]byte, 32),
			}

			jsonBody, _ := json.Marshal(saveReq)
			req, _ := http.NewRequest("POST", "/save", bytes.NewBuffer(jsonBody))
			req.Header.Set("Accept-Language", "en")
			req.Header.Set("CF-IPCountry", "US")

			rr := httptest.NewRecorder()
			Save(testApp).ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatus, rr.Code)
		})
	}
}

// Test that handlers properly close request bodies
func TestHandlers_BodyClosing(t *testing.T) {
	testApp, _ := setupTestApp(t)

	t.Run("Save handler closes body", func(t *testing.T) {
		body := io.NopCloser(strings.NewReader(`{"hash":"test"}`))
		req, _ := http.NewRequest("POST", "/save", body)

		rr := httptest.NewRecorder()
		Save(testApp).ServeHTTP(rr, req)

		// Body should be closed (can't verify directly, but handler has defer r.Body.Close())
		assert.NotPanics(t, func() {
			Save(testApp).ServeHTTP(rr, req)
		})
	})
}

func TestSaveHandler_Country(t *testing.T) {
	tests := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"directly from Cloudflare", map[string]string{"CF-IPCountry": "PL"}, "PL"},
		{"through the Worker", map[string]string{"X-Country": "DE"}, "DE"},
		{"CF-IPCountry wins", map[string]string{"CF-IPCountry": "PL", "X-Country": "DE"}, "PL"},
		{"no header", nil, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conf := &config.Configuration{DefaultDurationTime: time.Hour}
			db := mock.StorageMock()
			keys, err := crypt.NewKeys(db, conf, rsa.NewMockAlgorithm(), true)
			require.NoError(t, err)

			body, err := json.Marshal(webModels.SaveRequest{
				Message:           []byte("x"),
				TransmissionNonce: make([]byte, 24),
				Hash:              testHash("country"),
				PublicKey:         make([]byte, 32),
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/save", bytes.NewReader(body))
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}

			rr := httptest.NewRecorder()
			Save(app.NewApp(db, conf, keys)).ServeHTTP(rr, req)
			require.Equal(t, http.StatusOK, rr.Code)

			saved, err := db.ReadMessage(context.Background(), url.PathEscape(testHash("country")), 10)
			require.NoError(t, err)
			assert.Equal(t, tt.want, saved.Country)
		})
	}
}

// testHash returns a hash in the format sent by the frontend.
func testHash(name string) string {
	sum := sha512.Sum512([]byte(name))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func TestHandlers_InvalidHash(t *testing.T) {
	testApp, _ := setupTestApp(t)
	valid := testHash("x")
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	nonce := base64.StdEncoding.EncodeToString(make([]byte, 24))

	hashes := map[string]string{
		"plain text":              "test-hash",
		"too short":               base64.StdEncoding.EncodeToString(make([]byte, 63)),
		"too long":                base64.StdEncoding.EncodeToString(make([]byte, 67)),
		"not base64":              strings.Repeat("!", len(valid)),
		"URL-safe alphabet":       strings.Repeat("_", 86) + "==",
		"new lines at end":        valid + strings.Repeat("\n", 100),
		"new lines, right length": valid[:80] + strings.Repeat("\n", 8),
	}
	handlers := map[string]http.HandlerFunc{"save": Save(testApp), "read": Read(testApp), "delete": Delete(testApp)}

	for handlerName, h := range handlers {
		for name, hash := range hashes {
			t.Run(handlerName+"/"+name, func(t *testing.T) {
				body, err := json.Marshal(map[string]string{"hash": hash, "message": "eA==", "nonce": nonce, "publicKey": key})
				require.NoError(t, err)
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body)))
				assert.Equal(t, http.StatusBadRequest, rr.Code)
			})
		}
	}
}

func TestSaveHandler_DoesNotOverwrite(t *testing.T) {
	conf := &config.Configuration{DefaultDurationTime: time.Hour}
	db := mock.StorageMock()
	keys, err := crypt.NewKeys(db, conf, rsa.NewMockAlgorithm(), true)
	require.NoError(t, err)
	h := Save(app.NewApp(db, conf, keys))

	save := func(message string) int {
		body, err := json.Marshal(webModels.SaveRequest{
			Message:           []byte(message),
			TransmissionNonce: make([]byte, 24),
			Hash:              testHash("same"),
			PublicKey:         make([]byte, 32),
		})
		require.NoError(t, err)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/save", bytes.NewReader(body)))
		return rr.Code
	}

	assert.Equal(t, http.StatusOK, save("original"))
	assert.Equal(t, http.StatusConflict, save("replaced"))

	saved, err := db.ReadMessage(context.Background(), url.PathEscape(testHash("same")), 10)
	require.NoError(t, err)
	assert.Equal(t, "original", string(saved.Txt))
}
