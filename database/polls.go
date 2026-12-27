package database

import (
	"crypto/sha256"
	"encoding/hex"

	"watgbridge/state"

	"gorm.io/gorm/clause"
)

// PollOption is one option of a WhatsApp poll. Votes only contain the hashes of
// the chosen options, so the names have to be remembered.
type PollOption struct {
	PollId    string `gorm:"primaryKey;"` // Message ID of the poll
	Hash      string `gorm:"primaryKey;"` // Hex SHA-256 of the name
	Name      string
	Anonymous bool // WhatsApp hides who voted in this poll
}

func PollAddOptions(pollId string, names []string, anonymous bool) error {
	if len(names) == 0 {
		return nil
	}
	options := make([]PollOption, len(names))
	for i, name := range names {
		hash := sha256.Sum256([]byte(name))
		options[i] = PollOption{PollId: pollId, Hash: hex.EncodeToString(hash[:]), Name: name, Anonymous: anonymous}
	}
	return state.State.Database.Clauses(clause.OnConflict{DoNothing: true}).Create(&options).Error
}

// PollGetOptions returns the names of a poll's options by hash, and whether the
// poll is anonymous. The map is empty if the poll is unknown.
func PollGetOptions(pollId string) (map[string]string, bool, error) {
	var options []PollOption
	err := state.State.Database.Where("poll_id = ?", pollId).Find(&options).Error
	names := make(map[string]string, len(options))
	anonymous := false
	for _, option := range options {
		names[option.Hash] = option.Name
		anonymous = anonymous || option.Anonymous
	}
	return names, anonymous, err
}
