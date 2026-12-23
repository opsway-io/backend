package sso

import (
	"encoding/json"
	"errors"
	"testing"

	ssosvc "github.com/opsway-io/backend/internal/sso"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func parsePatch(t *testing.T, raw string) (ssosvc.SCIMUserInput, error) {
	var p scimPatch
	require.NoError(t, json.Unmarshal([]byte(raw), &p))
	return patchInput(p)
}

func TestPatchInputHandlesIdPDialects(t *testing.T) {
	// Okta
	in, err := parsePatch(t, `{"schemas":["`+scimPatchSchema+`"],"Operations":[{"op":"replace","value":{"active":false}}]}`)
	require.NoError(t, err)
	require.NotNil(t, in.Active)
	assert.False(t, *in.Active)

	// Entra ID sends booleans as strings and capitalised ops.
	in, err = parsePatch(t, `{"Operations":[{"op":"Replace","path":"active","value":"False"},{"op":"Add","path":"name.givenName","value":"Ada"},{"op":"replace","path":"title","value":"CTO"}]}`)
	require.NoError(t, err)
	assert.False(t, *in.Active)
	assert.Equal(t, "Ada", in.GivenName)

	_, err = parsePatch(t, `{"Operations":[{"op":"remove","path":"active"}]}`)
	assert.True(t, errors.Is(err, ssosvc.ErrSCIMInvalid))
	_, err = parsePatch(t, `{"Operations":[{"op":"replace","path":"active","value":{"x":1}}]}`)
	assert.True(t, errors.Is(err, ssosvc.ErrSCIMInvalid))
}

func TestUserBodyFallsBackToPrimaryEmail(t *testing.T) {
	var b scimUserBody
	require.NoError(t, json.Unmarshal([]byte(`{"userName":"ada","emails":[{"value":"a@x.io"},{"value":"ada@acme.io","primary":true}]}`), &b))
	assert.Equal(t, "ada@acme.io", b.input().UserName)
	require.NoError(t, json.Unmarshal([]byte(`{"userName":"Ada@Acme.io"}`), &b))
	assert.Equal(t, "Ada@Acme.io", b.input().UserName)
}

func TestUserNameFilter(t *testing.T) {
	m := userNameFilter.FindStringSubmatch(`userName eq "ada@acme.io"`)
	require.NotNil(t, m)
	assert.Equal(t, "ada@acme.io", m[1])
	assert.Nil(t, userNameFilter.FindStringSubmatch(`emails.value co "acme"`))
}
