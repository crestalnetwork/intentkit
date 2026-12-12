// Package teams manages teams and their membership: creation, profile
// edits, invites, joining, leaving, member removal, ownership transfer,
// plans and the default notification channel.
//
// A team has exactly one owner. Ownership moves only by transfer; invites
// grant admin or member. Membership writes lock the rows they check, so
// concurrent requests cannot leave a team without an owner or over its
// plan's seats.
package teams

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Error is a refused request; its text is shown to the user. Callers map it
// to a 400 response.
type Error string

func (e Error) Error() string { return string(e) }

// Refusals that callers map to specific responses.
var (
	// ErrNotOwner refuses an owner-only action.
	ErrNotOwner = errors.New("only the team owner can transfer ownership")
	// ErrInsufficientRole refuses removing an admin or owner as an admin.
	ErrInsufficientRole = errors.New("only owners can remove admins or owners")
	// ErrOwnerCannotLeave refuses the owner leaving its team.
	ErrOwnerCannotLeave = errors.New("owners cannot leave their team; transfer ownership first")
)

var idPattern = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)

// ValidateID checks a new team id's format.
func ValidateID(id string) error {
	switch {
	case len(id) < 3:
		return Error("Team ID must be at least 3 characters")
	case len(id) > 20:
		return Error("Team ID must be at most 20 characters")
	case !idPattern.MatchString(id):
		return Error("Team ID must start with a letter, contain only lowercase letters, digits, and hyphens, and not end with a hyphen")
	}
	return nil
}

// View is a team as the API returns it: the row plus the plan's display
// fields and, in per-user listings, the user's role.
type View struct {
	models.Team
	Role                *string `json:"role"`
	PlanName            string  `json:"plan_name"`
	PlanDescription     string  `json:"plan_description"`
	PlanSeats           int     `json:"plan_seats"`
	PlanMonthPriceCents int     `json:"plan_month_price_cents"`
	PlanYearPriceCents  int     `json:"plan_year_price_cents"`
}

// NewView renders a team; role "" leaves it null.
func NewView(t models.Team, role string) View {
	t.Plan = models.NormalizePlan(t.Plan)
	cfg := models.PlanConfigFor(t.Plan)
	v := View{Team: t, PlanName: cfg.Name, PlanDescription: cfg.Description, PlanSeats: cfg.Seats,
		PlanMonthPriceCents: cfg.MonthPriceCents, PlanYearPriceCents: cfg.YearPriceCents}
	if role != "" {
		v.Role = &role
	}
	return v
}

// Create inserts a team with creator as its owner.
func Create(ctx context.Context, db *gorm.DB, id, name, creator string) (*models.Team, error) {
	if err := ValidateID(id); err != nil {
		return nil, err
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`INSERT INTO teams (id, name, created_by, plan, public_agent_limit, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, now(), now()) ON CONFLICT (id) DO NOTHING`, id, name, creator, models.PlanNone)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return Error("Team ID is already taken")
		}
		return tx.Create(&models.TeamMember{TeamID: id, UserID: creator, Role: models.RoleOwner, JoinedAt: time.Now().UTC()}).Error
	})
	if err != nil {
		return nil, err
	}
	return models.GetTeam(ctx, db, id)
}

// Update changes a team's name and/or avatar (nil keeps the value).
func Update(ctx context.Context, db *gorm.DB, id string, name, avatar *string) (*models.Team, error) {
	values := map[string]any{"updated_at": time.Now().UTC()}
	if name != nil {
		values["name"] = *name
	}
	if avatar != nil {
		values["avatar"] = *avatar
	}
	if len(values) == 1 {
		return nil, Error("No updates provided")
	}
	res := db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", id).Updates(values)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, Error(fmt.Sprintf("Team %s not found", id))
	}
	return models.GetTeam(ctx, db, id)
}

// SetAvatarIfEmpty stores a generated avatar unless one was set meanwhile.
func SetAvatarIfEmpty(ctx context.Context, db *gorm.DB, id, avatar string) error {
	return db.WithContext(ctx).Exec(`UPDATE teams SET avatar = ?, updated_at = now()
		WHERE id = ? AND (avatar IS NULL OR avatar = '')`, avatar, id).Error
}

// newInviteCode returns 12 URL-safe random characters.
func newInviteCode() (string, error) {
	b := make([]byte, 9)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateInvite issues an invite code granting role (admin or member).
func CreateInvite(ctx context.Context, db *gorm.DB, teamID, invitedBy, role string, maxUses *int, expiresAt *time.Time) (*models.TeamInvite, error) {
	if role == models.RoleOwner {
		return nil, Error("Invites cannot grant the owner role; transfer ownership instead")
	}
	var n int64
	if err := db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", teamID).Count(&n).Error; err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, Error(fmt.Sprintf("Team %s not found", teamID))
	}
	code, err := newInviteCode()
	if err != nil {
		return nil, err
	}
	inv := &models.TeamInvite{
		ID: models.NewID(), TeamID: teamID, Code: code, InvitedBy: invitedBy, Role: role,
		MaxUses: maxUses, ExpiresAt: expiresAt, CreatedAt: time.Now().UTC(),
	}
	if err := db.WithContext(ctx).Create(inv).Error; err != nil {
		return nil, err
	}
	return inv, nil
}

// Join adds a user to the invite's team with the invite's role. The team
// row is locked while counting seats, so concurrent joins cannot exceed
// the plan's seats.
func Join(ctx context.Context, db *gorm.DB, code, userID string) (*models.Team, error) {
	var team models.Team
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var invites []models.TeamInvite
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("code = ?", code).Limit(1).Find(&invites).Error; err != nil {
			return err
		}
		// Owner invites are no longer issued; refuse any left from before.
		if len(invites) == 0 || invites[0].Role == models.RoleOwner {
			return Error("Invalid invite code")
		}
		inv := invites[0]
		if inv.ExpiresAt != nil && inv.ExpiresAt.Before(time.Now()) {
			return Error("Invite has expired")
		}
		if inv.MaxUses != nil && inv.UseCount >= *inv.MaxUses {
			return Error("Invite has reached maximum uses")
		}
		var teams []models.Team
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", inv.TeamID).Limit(1).Find(&teams).Error; err != nil {
			return err
		}
		if len(teams) == 0 {
			return Error("Team not found")
		}
		role, err := models.MemberRole(ctx, tx, inv.TeamID, userID)
		if err != nil {
			return err
		}
		if role != "" {
			return Error("User is already a member of this team")
		}
		cfg := models.PlanConfigFor(teams[0].Plan)
		var members int64
		if err := tx.Model(&models.TeamMember{}).Where("team_id = ?", inv.TeamID).Count(&members).Error; err != nil {
			return err
		}
		if int(members) >= cfg.Seats {
			return Error(fmt.Sprintf("Team has reached the maximum number of seats (%d) for the %s plan", cfg.Seats, cfg.Name))
		}
		if err := tx.Create(&models.TeamMember{TeamID: inv.TeamID, UserID: userID, Role: inv.Role, JoinedAt: time.Now().UTC()}).Error; err != nil {
			return err
		}
		team = teams[0]
		return tx.Exec("UPDATE team_invites SET use_count = use_count + 1 WHERE id = ?", inv.ID).Error
	})
	if err != nil {
		return nil, err
	}
	return &team, nil
}

// Member is a team member with profile info.
type Member struct {
	UserID           string    `json:"user_id"`
	TeamID           string    `json:"team_id"`
	Role             string    `json:"role"`
	JoinedAt         time.Time `json:"joined_at"`
	Name             *string   `json:"name"`
	Email            *string   `json:"email"`
	EVMWalletAddress *string   `json:"evm_wallet_address"`
}

// Members lists a team's members, oldest first.
func Members(ctx context.Context, db *gorm.DB, teamID string) ([]Member, error) {
	rows := []Member{}
	err := db.WithContext(ctx).Table("team_members m").
		Select("m.user_id, m.team_id, m.role, m.joined_at, u.name, u.email, u.evm_wallet_address").
		Joins("LEFT JOIN users u ON u.id = m.user_id").
		Where("m.team_id = ?", teamID).Order("m.joined_at, m.user_id").Scan(&rows).Error
	return rows, err
}

// lockRoles locks the membership rows of users (in id order, so concurrent
// writers cannot deadlock) and returns their roles.
func lockRoles(tx *gorm.DB, teamID string, users ...string) (map[string]string, error) {
	var rows []models.TeamMember
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("team_id = ? AND user_id IN ?", teamID, users).Order("user_id").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	roles := make(map[string]string, len(rows))
	for _, r := range rows {
		roles[r.UserID] = r.Role
	}
	return roles, nil
}

// Leave removes the user from the team. The owner cannot leave.
func Leave(ctx context.Context, db *gorm.DB, teamID, userID string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		roles, err := lockRoles(tx, teamID, userID)
		if err != nil {
			return err
		}
		switch roles[userID] {
		case "":
			return Error("Member not found")
		case models.RoleOwner:
			return ErrOwnerCannotLeave
		}
		return tx.Delete(&models.TeamMember{}, "team_id = ? AND user_id = ?", teamID, userID).Error
	})
}

// RemoveMember removes target from the team on behalf of actor (an admin
// or the owner). Admins can remove members only; nobody can remove the
// owner. Both roles are read under lock.
func RemoveMember(ctx context.Context, db *gorm.DB, teamID, actor, target string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		roles, err := lockRoles(tx, teamID, actor, target)
		if err != nil {
			return err
		}
		actorRole, targetRole := roles[actor], roles[target]
		if models.RoleLevel(actorRole) < models.RoleLevel(models.RoleAdmin) {
			return ErrInsufficientRole
		}
		if actorRole != models.RoleOwner && models.RoleLevel(targetRole) >= models.RoleLevel(models.RoleAdmin) {
			return ErrInsufficientRole
		}
		switch targetRole {
		case "":
			return Error("Member not found")
		case models.RoleOwner:
			return Error("Cannot remove or demote the last owner")
		}
		return tx.Delete(&models.TeamMember{}, "team_id = ? AND user_id = ?", teamID, target).Error
	})
}

// TransferOwnership makes newOwner the owner; the previous owner stays as
// an admin. It returns ErrNotOwner unless owner holds the role.
func TransferOwnership(ctx context.Context, db *gorm.DB, teamID, owner, newOwner string) error {
	if owner == newOwner {
		return Error("You already own this team")
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		roles, err := lockRoles(tx, teamID, owner, newOwner)
		if err != nil {
			return err
		}
		if roles[owner] != models.RoleOwner {
			return ErrNotOwner
		}
		if roles[newOwner] == "" {
			return Error("Member not found")
		}
		member := tx.Model(&models.TeamMember{}).Where("team_id = ? AND user_id = ?", teamID, owner)
		if err := member.Update("role", models.RoleAdmin).Error; err != nil {
			return err
		}
		return tx.Model(&models.TeamMember{}).Where("team_id = ? AND user_id = ?", teamID, newOwner).
			Update("role", models.RoleOwner).Error
	})
}

// TeamsOf lists the user's teams with the user's role, by name.
func TeamsOf(ctx context.Context, db *gorm.DB, userID string) ([]View, error) {
	var rows []struct {
		models.Team
		MemberRole string
	}
	err := db.WithContext(ctx).Table("teams").Select("teams.*, team_members.role AS member_role").
		Joins("JOIN team_members ON team_members.team_id = teams.id").
		Where("team_members.user_id = ?", userID).Order("teams.name, teams.id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]View, len(rows))
	for i, r := range rows {
		out[i] = NewView(r.Team, r.MemberRole)
	}
	return out, nil
}
