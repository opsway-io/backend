package sso

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	ssosvc "github.com/opsway-io/backend/internal/sso"
)

const (
	scimUserSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	scimListSchema  = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	scimErrorSchema = "urn:ietf:params:scim:api:messages:2.0:Error"
	scimPatchSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	scimContentType = "application/scim+json"
	scimMaxResults  = 200
)

var userNameFilter = regexp.MustCompile(`(?i)^\s*userName\s+eq\s+"([^"]+)"\s*$`)

func registerSCIM(g *echo.Group, h *Handlers) {
	g.Use(h.scimAuth)
	g.GET("/ServiceProviderConfig", h.scimServiceProviderConfig)
	g.GET("/ResourceTypes", h.scimResourceTypes)
	g.GET("/Schemas", h.scimSchemas)
	g.GET("/Users", h.scimListUsers)
	g.POST("/Users", h.scimCreateUser)
	g.GET("/Users/:id", h.scimGetUser)
	g.PUT("/Users/:id", h.scimReplaceUser)
	g.PATCH("/Users/:id", h.scimPatchUser)
	g.DELETE("/Users/:id", h.scimDeleteUser)
}

func scimJSON(c echo.Context, status int, v interface{}) error {
	c.Response().Header().Set(echo.HeaderContentType, scimContentType)
	c.Response().WriteHeader(status)
	return json.NewEncoder(c.Response()).Encode(v)
}

func scimError(c echo.Context, status int, detail string) error {
	return scimJSON(c, status, map[string]interface{}{
		"schemas": []string{scimErrorSchema}, "status": strconv.Itoa(status), "detail": detail,
	})
}

func (h *Handlers) scimAuth(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		typ, tok, ok := strings.Cut(c.Request().Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(typ, "Bearer") {
			return scimError(c, http.StatusUnauthorized, "missing bearer token")
		}
		teamID, err := h.SSO.TeamForSCIMToken(c.Request().Context(), strings.TrimSpace(tok))
		if err != nil {
			return scimError(c, http.StatusUnauthorized, "invalid token")
		}
		c.Set("scimTeamID", teamID)
		return next(c)
	}
}

func scimTeam(c echo.Context) uint { return c.Get("scimTeamID").(uint) }

func (h *Handlers) userResource(u *ssosvc.SCIMUser) map[string]interface{} {
	id := strconv.FormatUint(uint64(u.ID), 10)
	return map[string]interface{}{
		"schemas":     []string{scimUserSchema},
		"id":          id,
		"userName":    u.UserName,
		"displayName": u.DisplayName,
		"name":        map[string]string{"givenName": u.GivenName, "familyName": u.FamilyName, "formatted": strings.TrimSpace(u.GivenName + " " + u.FamilyName)},
		"emails":      []map[string]interface{}{{"value": u.UserName, "primary": true, "type": "work"}},
		"active":      u.Active,
		"meta": map[string]string{
			"resourceType": "User", "created": u.Created, "lastModified": u.Modified,
			"location": h.scimBaseURL() + "/Users/" + id,
		},
	}
}

func (h *Handlers) scimServiceProviderConfig(c echo.Context) error {
	return scimJSON(c, http.StatusOK, map[string]interface{}{
		"schemas":        []string{"urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"},
		"patch":          map[string]bool{"supported": true},
		"bulk":           map[string]interface{}{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":         map[string]interface{}{"supported": true, "maxResults": scimMaxResults},
		"changePassword": map[string]bool{"supported": false},
		"sort":           map[string]bool{"supported": false},
		"etag":           map[string]bool{"supported": false},
		"authenticationSchemes": []map[string]interface{}{{
			"type": "oauthbearertoken", "name": "Bearer token", "description": "Team SCIM token from Opsway Hub → Team & Access → Single sign-on", "primary": true,
		}},
	})
}

func (h *Handlers) scimResourceTypes(c echo.Context) error {
	return scimJSON(c, http.StatusOK, map[string]interface{}{
		"schemas": []string{scimListSchema}, "totalResults": 1,
		"Resources": []map[string]interface{}{{
			"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:ResourceType"},
			"id":      "User", "name": "User", "endpoint": "/Users", "schema": scimUserSchema,
		}},
	})
}

func (h *Handlers) scimSchemas(c echo.Context) error {
	return scimJSON(c, http.StatusOK, map[string]interface{}{
		"schemas": []string{scimListSchema}, "totalResults": 1,
		"Resources": []map[string]interface{}{{
			"id": scimUserSchema, "name": "User",
			"attributes": []map[string]interface{}{
				{"name": "userName", "type": "string", "required": true, "uniqueness": "server"},
				{"name": "name", "type": "complex"},
				{"name": "displayName", "type": "string"},
				{"name": "emails", "type": "complex", "multiValued": true},
				{"name": "active", "type": "boolean"},
			},
		}},
	})
}

func (h *Handlers) scimListUsers(c echo.Context) error {
	filter := ""
	if f := c.QueryParam("filter"); f != "" {
		m := userNameFilter.FindStringSubmatch(f)
		if m == nil {
			return scimError(c, http.StatusBadRequest, `only 'userName eq "..."' filters are supported`)
		}
		filter = m[1]
	}
	start, _ := strconv.Atoi(c.QueryParam("startIndex"))
	if start < 1 {
		start = 1
	}
	count, err := strconv.Atoi(c.QueryParam("count"))
	if err != nil || count < 0 || count > scimMaxResults {
		count = scimMaxResults
	}
	users, total, err := h.SSO.SCIMList(c.Request().Context(), scimTeam(c), filter, start-1, count)
	if err != nil {
		return scimError(c, http.StatusInternalServerError, "failed to list users")
	}
	resources := make([]map[string]interface{}, 0, len(users))
	for i := range users {
		resources = append(resources, h.userResource(&users[i]))
	}
	return scimJSON(c, http.StatusOK, map[string]interface{}{
		"schemas": []string{scimListSchema}, "totalResults": total, "startIndex": start,
		"itemsPerPage": len(resources), "Resources": resources,
	})
}

type scimUserBody struct {
	UserName    string `json:"userName"`
	DisplayName string `json:"displayName"`
	Name        struct {
		GivenName  string `json:"givenName"`
		FamilyName string `json:"familyName"`
	} `json:"name"`
	Emails []struct {
		Value   string `json:"value"`
		Primary bool   `json:"primary"`
	} `json:"emails"`
	Active *bool `json:"active"`
}

func (b scimUserBody) input() ssosvc.SCIMUserInput {
	userName := b.UserName
	if !strings.Contains(userName, "@") {
		for _, e := range b.Emails {
			if e.Primary || userName == "" || !strings.Contains(userName, "@") {
				userName = e.Value
			}
		}
	}
	return ssosvc.SCIMUserInput{
		UserName: userName, GivenName: b.Name.GivenName, FamilyName: b.Name.FamilyName,
		DisplayName: b.DisplayName, Active: b.Active,
	}
}

func readJSON(c echo.Context, v interface{}) error {
	body, err := io.ReadAll(io.LimitReader(c.Request().Body, 1<<20))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func (h *Handlers) scimResult(c echo.Context, status int, u *ssosvc.SCIMUser, err error) error {
	switch {
	case errors.Is(err, ssosvc.ErrSCIMNotFound):
		return scimError(c, http.StatusNotFound, "user not found")
	case errors.Is(err, ssosvc.ErrSCIMConflict):
		return scimJSON(c, http.StatusConflict, map[string]interface{}{
			"schemas": []string{scimErrorSchema}, "status": "409", "scimType": "uniqueness", "detail": "user already exists",
		})
	case errors.Is(err, ssosvc.ErrSCIMInvalid):
		return scimError(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, ssosvc.ErrNotConfigured):
		return scimError(c, http.StatusBadRequest, "single sign-on is not configured")
	case err != nil:
		h.Logger.WithError(err).Error("scim request failed")
		return scimError(c, http.StatusInternalServerError, "internal error")
	}
	return scimJSON(c, status, h.userResource(u))
}

func userID(c echo.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	return uint(id), err == nil
}

func (h *Handlers) scimGetUser(c echo.Context) error {
	id, ok := userID(c)
	if !ok {
		return scimError(c, http.StatusNotFound, "user not found")
	}
	u, err := h.SSO.SCIMGet(c.Request().Context(), scimTeam(c), id)
	return h.scimResult(c, http.StatusOK, u, err)
}

func (h *Handlers) scimCreateUser(c echo.Context) error {
	var b scimUserBody
	if err := readJSON(c, &b); err != nil {
		return scimError(c, http.StatusBadRequest, "invalid JSON")
	}
	u, err := h.SSO.SCIMCreate(c.Request().Context(), scimTeam(c), b.input())
	return h.scimResult(c, http.StatusCreated, u, err)
}

func (h *Handlers) scimReplaceUser(c echo.Context) error {
	id, ok := userID(c)
	if !ok {
		return scimError(c, http.StatusNotFound, "user not found")
	}
	var b scimUserBody
	if err := readJSON(c, &b); err != nil {
		return scimError(c, http.StatusBadRequest, "invalid JSON")
	}
	u, err := h.SSO.SCIMUpdate(c.Request().Context(), scimTeam(c), id, b.input())
	return h.scimResult(c, http.StatusOK, u, err)
}

type scimPatch struct {
	Schemas    []string `json:"schemas"`
	Operations []struct {
		Op    string          `json:"op"`
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	} `json:"Operations"`
}

// patchInput maps the replace/add operations IdPs send (Okta, Entra ID) onto
// name and active changes.
func patchInput(p scimPatch) (ssosvc.SCIMUserInput, error) {
	var in ssosvc.SCIMUserInput
	setBool := func(raw json.RawMessage) error {
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			var s string // Entra ID sends "False"
			if err2 := json.Unmarshal(raw, &s); err2 != nil {
				return err
			}
			b = strings.EqualFold(s, "true")
		}
		in.Active = &b
		return nil
	}
	setString := func(raw json.RawMessage, dst *string) error { return json.Unmarshal(raw, dst) }
	for _, op := range p.Operations {
		switch strings.ToLower(op.Op) {
		case "replace", "add":
		default:
			return in, fmt.Errorf("%w: unsupported op %q", ssosvc.ErrSCIMInvalid, op.Op)
		}
		var err error
		switch strings.ToLower(op.Path) {
		case "active":
			err = setBool(op.Value)
		case "displayname":
			err = setString(op.Value, &in.DisplayName)
		case "name.givenname":
			err = setString(op.Value, &in.GivenName)
		case "name.familyname":
			err = setString(op.Value, &in.FamilyName)
		case "":
			var b scimUserBody
			if err = json.Unmarshal(op.Value, &b); err == nil {
				v := b.input()
				in.DisplayName, in.GivenName, in.FamilyName = v.DisplayName, v.GivenName, v.FamilyName
				if b.Active != nil {
					in.Active = b.Active
				}
			}
		default:
			// Attributes Opsway does not store (e.g. title, emails) are ignored.
		}
		if err != nil {
			return in, fmt.Errorf("%w: bad value for %q", ssosvc.ErrSCIMInvalid, op.Path)
		}
	}
	return in, nil
}

func (h *Handlers) scimPatchUser(c echo.Context) error {
	id, ok := userID(c)
	if !ok {
		return scimError(c, http.StatusNotFound, "user not found")
	}
	var p scimPatch
	if err := readJSON(c, &p); err != nil {
		return scimError(c, http.StatusBadRequest, "invalid JSON")
	}
	in, err := patchInput(p)
	if err != nil {
		return scimError(c, http.StatusBadRequest, err.Error())
	}
	u, err := h.SSO.SCIMUpdate(c.Request().Context(), scimTeam(c), id, in)
	return h.scimResult(c, http.StatusOK, u, err)
}

func (h *Handlers) scimDeleteUser(c echo.Context) error {
	id, ok := userID(c)
	if !ok {
		return scimError(c, http.StatusNotFound, "user not found")
	}
	if err := h.SSO.SCIMDelete(c.Request().Context(), scimTeam(c), id); err != nil {
		return h.scimResult(c, 0, nil, err)
	}
	return c.NoContent(http.StatusNoContent)
}
