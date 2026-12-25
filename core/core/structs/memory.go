package structs

// MemorySettings is the optional core memory block shared with clients.
// Changes are persisted immediately and take effect after the next core
// restart.
type MemorySettings struct {
	DisableTransparentHugePages bool `json:"disable_transparent_huge_pages"`
}

type SetMemorySettingsData struct {
	Config MemorySettings `json:"config"`
}

type MemorySettingsUpdated struct {
	Config MemorySettings `json:"config"`
}
