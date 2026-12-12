package models

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Link levels: who a linked account belongs to and who may manage it.
const (
	// LinkLevelTeam accounts are linked by a team admin and shared by
	// every member.
	LinkLevelTeam = "team"
	// LinkLevelUser accounts are linked by each member for themselves.
	LinkLevelUser = "user"
)

// Link statuses. Rows start pending when the OAuth flow starts and become
// active on completion; status syncs may later set whatever the provider
// reports (expired, revoked, ...).
const (
	LinkStatusPending = "pending"
	LinkStatusActive  = "active"
)

// TeamLink is one linked (or in-flight) external app account of a team,
// held at Composio under the team's Composio user.
type TeamLink struct {
	ID     string `gorm:"primaryKey" json:"id"`
	TeamID string `json:"team_id"`
	// App is the whitelist key, e.g. "gmail".
	App   string `json:"app"`
	Level string `json:"level"`
	// UserID owns a user-level link; nil for team-level links.
	UserID *string `json:"user_id"`
	// ConnectedAccountID is the Composio connected account (ca_...).
	ConnectedAccountID string    `json:"connected_account_id"`
	Status             string    `json:"status"`
	AccountLabel       *string   `json:"account_label"`
	CreatedBy          string    `json:"created_by"`
	CreatedAt          time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt          time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (TeamLink) TableName() string { return "team_links" }

// GetTeamLink loads a link; nil when missing.
func GetTeamLink(ctx context.Context, db *gorm.DB, id string) (*TeamLink, error) {
	return takeTeamLink(db.WithContext(ctx).Where("id = ?", id))
}

// GetTeamLinkByAccount loads the link of a Composio connected account; nil
// when missing.
func GetTeamLinkByAccount(ctx context.Context, db *gorm.DB, accountID string) (*TeamLink, error) {
	return takeTeamLink(db.WithContext(ctx).Where("connected_account_id = ?", accountID))
}

func takeTeamLink(q *gorm.DB) (*TeamLink, error) {
	var l TeamLink
	err := q.Take(&l).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// ListTeamLinks lists all of a team's links, every level and user, oldest
// first. Anything shown to a viewer must go through ListVisibleTeamLinks
// (or be filtered) instead.
func ListTeamLinks(ctx context.Context, db *gorm.DB, teamID string) ([]TeamLink, error) {
	var rows []TeamLink
	err := db.WithContext(ctx).Where("team_id = ?", teamID).Order("created_at, id").Find(&rows).Error
	return rows, err
}

// ListVisibleTeamLinks lists the links one viewer may use or see, oldest
// first: team-level links plus the viewer's own user-level links. An empty
// viewer gets team-level links only; an empty status matches any.
func ListVisibleTeamLinks(ctx context.Context, db *gorm.DB, teamID, viewer, status string) ([]TeamLink, error) {
	q := db.WithContext(ctx).Where("team_id = ?", teamID)
	if viewer == "" {
		q = q.Where("level = ?", LinkLevelTeam)
	} else {
		q = q.Where("(level = ? OR user_id = ?)", LinkLevelTeam, viewer)
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var rows []TeamLink
	err := q.Order("created_at, id").Find(&rows).Error
	return rows, err
}

// CreateTeamLink inserts l as a new pending link, filling its id and
// timestamps. UserID must be set exactly for user-level links: visibility
// and the unlink ownership check rely on that pairing.
func CreateTeamLink(ctx context.Context, db *gorm.DB, l *TeamLink) error {
	if (l.Level == LinkLevelUser) != (l.UserID != nil) {
		return fmt.Errorf("user_id must be set for user-level links and nil for team-level")
	}
	if l.ID == "" {
		l.ID = NewID()
	}
	now := time.Now().UTC()
	l.Status, l.CreatedAt, l.UpdatedAt = LinkStatusPending, now, now
	return db.WithContext(ctx).Create(l).Error
}

// SetTeamLinkStatus updates a link's status, and its label when label is
// not nil. It returns the updated link, nil when the row is gone.
func SetTeamLinkStatus(ctx context.Context, db *gorm.DB, id, status string, label *string) (*TeamLink, error) {
	updates := map[string]any{"status": status, "updated_at": time.Now().UTC()}
	if label != nil {
		updates["account_label"] = *label
	}
	var rows []TeamLink
	err := db.WithContext(ctx).Model(&rows).Clauses(clause.Returning{}).
		Where("id = ?", id).Updates(updates).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// SetTeamLinkStatuses updates several links' statuses in one transaction.
func SetTeamLinkStatuses(ctx context.Context, db *gorm.DB, statuses map[string]string) error {
	if len(statuses) == 0 {
		return nil
	}
	now := time.Now().UTC()
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// A fixed lock order: concurrent syncs of a team never deadlock.
		for _, id := range slices.Sorted(maps.Keys(statuses)) {
			if err := tx.Model(&TeamLink{}).Where("id = ?", id).
				Updates(map[string]any{"status": statuses[id], "updated_at": now}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteTeamLink deletes a link row.
func DeleteTeamLink(ctx context.Context, db *gorm.DB, id string) error {
	return db.WithContext(ctx).Where("id = ?", id).Delete(&TeamLink{}).Error
}

// DeletePendingTeamLinks drops the pending attempts of a team's app and
// returns their connected account ids (to clean up at Composio). With a
// user only that user's user-level attempts match, so one member's new
// attempt never drops another's; without, only team-level ones, so rows
// from before an app changed level are never cross-deleted.
func DeletePendingTeamLinks(ctx context.Context, db *gorm.DB, teamID, app, userID string) ([]string, error) {
	q := db.WithContext(ctx).Where("team_id = ? AND app = ? AND status = ?", teamID, app, LinkStatusPending)
	if userID != "" {
		q = q.Where("user_id = ?", userID)
	} else {
		q = q.Where("level = ?", LinkLevelTeam)
	}
	var rows []TeamLink
	if err := q.Clauses(clause.Returning{Columns: []clause.Column{{Name: "connected_account_id"}}}).
		Delete(&rows).Error; err != nil {
		return nil, err
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ConnectedAccountID
	}
	return ids, nil
}
