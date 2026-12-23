package passkey

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"
	_ "github.com/opsway-io/backend/internal/connectors/postgres" // registers GORM serializers used by entities
	"github.com/opsway-io/backend/internal/entities"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	testcontainersredis "github.com/testcontainers/testcontainers-go/modules/redis"
	"github.com/testcontainers/testcontainers-go/wait"
	gormpostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
)

const (
	testRPID   = "opsway.test"
	testOrigin = "https://my.opsway.test"
)

var b64 = base64.RawURLEncoding

// softAuthenticator is a minimal platform authenticator: one P-256 key,
// "none" attestation, a discoverable credential.
type softAuthenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	handle []byte
	count  uint32
}

func newSoftAuthenticator(t *testing.T) *softAuthenticator {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return &softAuthenticator{key: k, credID: id}
}

func (a *softAuthenticator) authData(attested bool) []byte {
	rp := sha256.Sum256([]byte(testRPID))
	flags := byte(0x01 | 0x04) // user present, user verified
	if attested {
		flags |= 0x40
	}
	out := append([]byte{}, rp[:]...)
	out = append(out, flags)
	cnt := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt, a.count)
	out = append(out, cnt...)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID
		l := make([]byte, 2)
		binary.BigEndian.PutUint16(l, uint16(len(a.credID)))
		out = append(out, l...)
		out = append(out, a.credID...)
		x := a.key.PublicKey.X.FillBytes(make([]byte, 32))
		y := a.key.PublicKey.Y.FillBytes(make([]byte, 32))
		cose, _ := cbor.Marshal(map[int]interface{}{1: 2, 3: -7, -1: 1, -2: x, -3: y})
		out = append(out, cose...)
	}
	return out
}

func clientData(typ string, challenge []byte) []byte {
	b, _ := json.Marshal(map[string]string{"type": typ, "challenge": b64.EncodeToString(challenge), "origin": testOrigin})
	return b
}

func (a *softAuthenticator) create(t *testing.T, opts *protocol.CredentialCreation) []byte {
	a.handle = []byte(opts.Response.User.ID.(protocol.URLEncodedBase64))
	att, err := cbor.Marshal(map[string]interface{}{"fmt": "none", "attStmt": map[string]interface{}{}, "authData": a.authData(true)})
	require.NoError(t, err)
	body, _ := json.Marshal(map[string]interface{}{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64.EncodeToString(clientData("webauthn.create", opts.Response.Challenge)),
			"attestationObject": b64.EncodeToString(att),
		},
	})
	return body
}

func (a *softAuthenticator) get(t *testing.T, challenge []byte) []byte {
	a.count++
	ad := a.authData(false)
	cd := clientData("webauthn.get", challenge)
	h := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), h[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	require.NoError(t, err)
	body, _ := json.Marshal(map[string]interface{}{
		"id": b64.EncodeToString(a.credID), "rawId": b64.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]string{
			"clientDataJSON":    b64.EncodeToString(cd),
			"authenticatorData": b64.EncodeToString(ad),
			"signature":         b64.EncodeToString(sig),
			"userHandle":        b64.EncodeToString(a.handle),
		},
	})
	return body
}

func TestPasskeyRegisterAndSignIn(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	ctx := context.Background()

	pg, err := postgres.Run(ctx, "postgres:16-alpine",
		postgres.WithDatabase("opsway"), postgres.WithUsername("user"), postgres.WithPassword("password"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	require.NoError(t, err)
	defer func() { _ = pg.Terminate(ctx) }()
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	db, err := gorm.Open(gormpostgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&entities.User{}, &entities.Passkey{}))

	rc, err := testcontainersredis.Run(ctx, "redis:7-alpine")
	require.NoError(t, err)
	defer func() { _ = rc.Terminate(ctx) }()
	conn, err := rc.ConnectionString(ctx)
	require.NoError(t, err)
	ropts, err := redisclient.ParseURL(conn)
	require.NoError(t, err)
	rdb := redisclient.NewClient(ropts)

	_, err = NewService(db, rdb, Config{}, "s")
	require.ErrorIs(t, err, ErrDisabled)
	svcI, err := NewService(db, rdb, Config{RPID: testRPID, RPOrigins: []string{testOrigin}}, "test-secret")
	require.NoError(t, err)
	svc := svcI.(*ServiceImpl)

	u := &entities.User{Name: "Ada", Email: "ada@example.com"}
	require.NoError(t, db.Create(u).Error)
	auth := newSoftAuthenticator(t)

	// Registration
	creation, err := svc.BeginRegistration(ctx, u)
	require.NoError(t, err)
	assert.Equal(t, protocol.ResidentKeyRequirementRequired, creation.Response.AuthenticatorSelection.ResidentKey)
	handle := []byte(creation.Response.User.ID.(protocol.URLEncodedBase64))
	assert.Len(t, handle, 32, "user handle is an opaque HMAC, not the account ID")
	assert.Equal(t, handle, svc.userHandle(u.ID))
	assert.NotEqual(t, handle, svc.userHandle(u.ID+1))
	row, err := svc.FinishRegistration(ctx, u, "  MacBook  ", auth.create(t, creation))
	require.NoError(t, err)
	assert.Equal(t, "MacBook", row.Name)
	// The ceremony is single use.
	_, err = svc.FinishRegistration(ctx, u, "again", auth.create(t, creation))
	assert.ErrorIs(t, err, ErrSession)

	// Usernameless sign-in
	assertion, ceremony, err := svc.BeginLogin(ctx)
	require.NoError(t, err)
	userID, err := svc.FinishLogin(ctx, ceremony, auth.get(t, assertion.Response.Challenge))
	require.NoError(t, err)
	assert.Equal(t, u.ID, userID)
	_, err = svc.FinishLogin(ctx, ceremony, auth.get(t, assertion.Response.Challenge))
	assert.ErrorIs(t, err, ErrSession, "a login ceremony must not be replayable")

	rows, err := svc.List(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.NotNil(t, rows[0].LastUsedAt)

	// A forged signature (another key with the same credential ID) is rejected.
	forger := newSoftAuthenticator(t)
	forger.credID, forger.handle, forger.count = auth.credID, auth.handle, 10
	assertion, ceremony, err = svc.BeginLogin(ctx)
	require.NoError(t, err)
	_, err = svc.FinishLogin(ctx, ceremony, forger.get(t, assertion.Response.Challenge))
	assert.ErrorIs(t, err, ErrCredential)

	// Deleting needs the owner.
	assert.ErrorIs(t, svc.Delete(ctx, u.ID+1, row.ID), ErrNotFound)
	require.NoError(t, svc.Delete(ctx, u.ID, row.ID))
	assertion, ceremony, err = svc.BeginLogin(ctx)
	require.NoError(t, err)
	_, err = svc.FinishLogin(ctx, ceremony, auth.get(t, assertion.Response.Challenge))
	assert.ErrorIs(t, err, ErrCredential, "a deleted passkey must not sign in")
}
