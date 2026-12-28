package helpers

import (
	"github.com/go-playground/validator"
	"github.com/pkg/errors"
)

type Validator struct {
	validator *validator.Validate
}

func NewValidator() *Validator {
	v := validator.New()

	_ = v.RegisterValidation("teamRole", TeamRoleValidator)

	return &Validator{
		validator: v,
	}
}

func (cv *Validator) Validate(i interface{}) error {
	return errors.Wrap(cv.validator.Struct(i), "validation failed")
}

var AllowedRoles = []string{"MEMBER", "ADMIN", "OWNER"}

func TeamRoleValidator(fl validator.FieldLevel) bool {
	for _, role := range AllowedRoles {
		if role == fl.Field().String() {
			return true
		}
	}

	return false
}

var AllowedMonitorFrequencies = []uint64{
	30,    // 30 seconds
	60,    // 1 minute
	300,   // 5 minutes
	600,   // 10 minutes
	900,   // 15 minutes
	1800,  // 30 minutes
	3600,  // 1 hour
	43200, // 12 hours
	86400, // 1 day
}

var AllowedMonitorMethods = []string{"GET", "POST", "PUT", "DELETE", "HEAD", "OPTIONS", "PATCH", "TCP", "ICMP", "DNS", "POSTGRES", "MYSQL", "REDIS", "BROWSER", "WEBSOCKET", "UDP"}

var AllowedBodyTypes = []string{"NONE", "RAW", "JSON", "GRAPHQL", "XML"}

var AllowedMonitorStates = []string{"ACTIVE", "INACTIVE", "MAINTENANCE"}
