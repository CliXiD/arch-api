// Package auth validates Keycloak access tokens and maps their claims to a Principal.
package auth

import "context"

// Role is an arch realm role.
type Role string

// The ranked arch realm roles, lowest first.
const (
	RoleViewer Role = "viewer"
	RoleEditor Role = "editor"
	RoleAdmin  Role = "admin"
)

// RoleCab is the change advisory board role ([SPEC-identity-access-03]). It is outside the
// ranking: admin never implies it and it implies no other role.
const RoleCab Role = "cab"

// orderedRoles is the order in which effective roles are listed.
var orderedRoles = []Role{RoleViewer, RoleEditor, RoleAdmin}

// Actor kinds.
const (
	ActorUser    = "user"
	ActorService = "service"
)

// Principal is the authenticated caller.
type Principal struct {
	Subject   string
	Name      string
	Username  string // preferred_username; for a service account, its client id
	Email     string
	Roles     []Role
	Teams     []string
	ActorKind string
}

// Has reports whether the principal's effective roles include role.
func (p Principal) Has(role Role) bool {
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// Claims are the token claims the API reads. Subject is filled from the registered `sub` claim.
type Claims struct {
	Subject           string      `json:"-"`
	Name              string      `json:"name"`
	PreferredUsername string      `json:"preferred_username"`
	Email             string      `json:"email"`
	ClientID          string      `json:"client_id"`
	AuthorizedParty   string      `json:"azp"`
	Teams             []string    `json:"teams"`
	RealmAccess       RealmAccess `json:"realm_access"`
}

// RealmAccess is the `realm_access` claim.
type RealmAccess struct {
	Roles []string `json:"roles"`
}

// EffectiveRoles expands realm roles: admin implies editor, editor implies viewer. cab is kept
// on its own, after the ranked roles. Other role names are ignored. The result is always ordered
// viewer, editor, admin, cab.
func EffectiveRoles(realmRoles []string) []Role {
	rank := -1
	cab := false
	for _, name := range realmRoles {
		if name == string(RoleCab) {
			cab = true
		}
		for i, r := range orderedRoles {
			if name == string(r) && i > rank {
				rank = i
			}
		}
	}
	roles := make([]Role, 0, rank+2)
	roles = append(roles, orderedRoles[:rank+1]...)
	if cab {
		roles = append(roles, RoleCab)
	}
	return roles
}

// PrincipalFromClaims maps validated claims to a Principal. A token is a service account only when
// its `client_id` claim is set and equals `azp`; it is then identified by that client id (subject,
// name and username). Every other token is a user, whatever its username.
func PrincipalFromClaims(c Claims) Principal {
	p := Principal{
		Roles:     EffectiveRoles(c.RealmAccess.Roles),
		Teams:     c.Teams,
		ActorKind: ActorUser,
		Subject:   c.Subject,
		Name:      c.Name,
		Username:  c.PreferredUsername,
		Email:     c.Email,
	}
	if p.Teams == nil {
		p.Teams = []string{}
	}
	if c.ClientID != "" && c.ClientID == c.AuthorizedParty {
		p.ActorKind = ActorService
		p.Subject = c.ClientID
		p.Name = c.ClientID
		p.Username = c.ClientID
		return p
	}
	if p.Name == "" {
		p.Name = c.PreferredUsername
	}
	return p
}

type principalKey struct{}

// WithPrincipal returns a copy of ctx carrying p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the principal in ctx, if any.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
