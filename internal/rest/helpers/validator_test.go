package helpers

import (
	"testing"

	"github.com/opsway-io/backend/internal/entities"
	"github.com/stretchr/testify/assert"
)

type roleStruct struct {
	Role entities.TeamRole `validate:"required,teamRole"`
}

func TestTeamRoleValidator(t *testing.T) {
	v := NewValidator()
	for _, role := range []entities.TeamRole{entities.TeamRoleOwner, entities.TeamRoleAdmin, entities.TeamRoleMember} {
		assert.NoError(t, v.Validate(roleStruct{Role: role}), role)
	}
	assert.Error(t, v.Validate(roleStruct{Role: "SUPERUSER"}))
}
