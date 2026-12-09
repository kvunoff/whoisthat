package db

import (
	"strings"

	"whoisthat-core/structs"
)

type SubscriptionFields struct {
	ProviderInterval *int64
	LastUpdated      *int64
	LastChecked      *int64
	Title            *string
	Upload           *int64
	Download         *int64
	Total            *int64
	Expires          *int64
	Format           *string
	ETag             *string
	LastModified     *string
	ValidatorURL     *string
}

func (db *DB) MergeSubscriptionFields(group_id int, f SubscriptionFields) (structs.Group, error) {
	unlock := db.lockGroup(group_id)
	defer unlock()
	db.mu.Lock()
	defer db.mu.Unlock()

	group, err := db.loadGroupConfig(group_id)
	if err != nil {
		return group, err
	}
	if f.ProviderInterval != nil {
		group.SubUpdateInterval = *f.ProviderInterval
	}
	if f.LastUpdated != nil {
		group.SubLastUpdated = *f.LastUpdated
	}
	if f.LastChecked != nil {
		group.SubLastChecked = *f.LastChecked
	}
	if f.Upload != nil {
		group.SubUpload = *f.Upload
	}
	if f.Download != nil {
		group.SubDownload = *f.Download
	}
	if f.Total != nil {
		group.SubTotal = *f.Total
	}
	if f.Expires != nil {
		group.SubExpires = *f.Expires
	}
	if f.Format != nil {
		group.SubscriptionFormat = *f.Format
	}
	if f.ETag != nil {
		group.SubETag = *f.ETag
	}
	if f.LastModified != nil {
		group.SubLastModified = *f.LastModified
	}
	if f.ValidatorURL != nil {
		group.SubValidatorURL = *f.ValidatorURL
	}
	if f.Title != nil {
		title := strings.TrimSpace(*f.Title)
		if title != "" {
			if group.Name == "" || group.Name == group.SubName {
				group.Name = title
			}
			group.SubName = title
		}
	}
	if err := db.updateGroup(group); err != nil {
		return group, err
	}
	return group, nil
}

// GetAllGroupConfigs returns group configs without loading their profiles. The
// auto-update scheduler runs often enough that decrypting every profile file
// just to read subscription state would be wasteful.
