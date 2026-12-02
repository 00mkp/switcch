// Package account is the registry of Claude accounts switcch manages: their
// identities (persisted in a JSON state file). Each account's backup credential
// is stored separately (see internal/credfile), never in the state file.
package account

// Account is a registered Claude account's identity. It holds no secrets.
type Account struct {
	Slot        int    `json:"slot"`
	Email       string `json:"email"`
	AccountUUID string `json:"accountUuid,omitempty"`
	OrgUUID     string `json:"orgUuid,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	OrgName     string `json:"orgName,omitempty"`
	Alias       string `json:"alias,omitempty"`
	// Fallback is the ordered list of slots this account's sessions fail over
	// to. Stored by slot so alias renames don't break it. Empty = pinned.
	Fallback []int `json:"fallback,omitempty"`
	// Limit (1–100) is this account's own usage line: chats leave it there and
	// never move onto it past it. 0 = use the global threshold.
	Limit float64 `json:"limit,omitempty"`
	// Prepare and Overrun override the global prepare / turnOverrun settings
	// for this account (nil / "" = use the global one).
	Prepare *float64 `json:"prepare,omitempty"`
	Overrun string   `json:"overrun,omitempty"`
}
