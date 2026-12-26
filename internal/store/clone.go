package store

import (
	"maps"
	"slices"

	"github.com/blkhole-sh/blkhole/internal/config"
)

// cloneGlobalConfig returns a deep copy of src so callers cannot mutate
// in-memory GlobalConfig slices, maps, or optional pointers outside the store's locks.
func cloneGlobalConfig(src *config.GlobalConfig) *config.GlobalConfig {
	if src == nil {
		return nil
	}
	dst := &config.GlobalConfig{
		Settings: src.Settings,
		Baseline: slices.Clone(src.Baseline),
	}

	// Copy optional pointer fields independently so callers cannot alias store state.
	if src.Settings.LogRetentionDays != nil {
		v := *src.Settings.LogRetentionDays
		dst.Settings.LogRetentionDays = &v
	}

	// Deep-copy each list definition (including its block/allow slices).
	if src.Lists != nil {
		dst.Lists = make(map[string]config.ListDef, len(src.Lists))
		for k, v := range src.Lists {
			dst.Lists[k] = cloneListDef(v)
		}
	}
	return dst
}

// cloneUserConfig returns a deep copy of src, preserving the distinction between
// a nil Baseline (inherit global) and a non-nil empty Baseline ([] = disabled).
func cloneUserConfig(src *config.UserConfig) *config.UserConfig {
	if src == nil {
		return nil
	}
	dst := &config.UserConfig{
		Settings: src.Settings,
	}

	// Copy optional logging flag independently.
	if src.Settings.Logging != nil {
		v := *src.Settings.Logging
		dst.Settings.Logging = &v
	}

	// Clone device map and user-defined list map.
	if src.Devices != nil {
		dst.Devices = maps.Clone(src.Devices)
	}
	if src.Lists != nil {
		dst.Lists = make(map[string]config.ListDef, len(src.Lists))
		for k, v := range src.Lists {
			dst.Lists[k] = cloneListDef(v)
		}
	}

	// Preserve non-nil empty slice so an explicit "baseline: []" override is not lost.
	if src.Baseline != nil {
		cp := slices.Clone(*src.Baseline)
		if cp == nil {
			cp = []string{}
		}
		dst.Baseline = &cp
	}

	// Deep-copy each schedule including its device targets, list refs, and when map.
	if src.Schedules != nil {
		dst.Schedules = make(map[string]config.ScheduleDef, len(src.Schedules))
		for k, s := range src.Schedules {
			sc := config.ScheduleDef{
				Devices: config.DeviceTargets{
					All:   s.Devices.All,
					Names: slices.Clone(s.Devices.Names),
				},
				Lists: slices.Clone(s.Lists),
				When:  maps.Clone(s.When),
			}
			if s.Enabled != nil {
				v := *s.Enabled
				sc.Enabled = &v
			}
			dst.Schedules[k] = sc
		}
	}
	return dst
}

// cloneListDef copies a ListDef and its inline block/allow domain slices.
func cloneListDef(src config.ListDef) config.ListDef {
	return config.ListDef{
		Source: src.Source,
		Block:  slices.Clone(src.Block),
		Allow:  slices.Clone(src.Allow),
	}
}

// cloneUserAuth returns a deep copy of src including device hashes and passkey
// transport slices so WebAuthn mutations cannot race with concurrent readers.
func cloneUserAuth(src *config.UserAuth) *config.UserAuth {
	if src == nil {
		return nil
	}
	dst := &config.UserAuth{
		AuthRevision: src.AuthRevision,
		MCPToken:     src.MCPToken,
		WebAuthn: config.WebAuthnAuth{
			UserID: src.WebAuthn.UserID,
		},
	}

	// Copy device-name -> DNS hash mapping.
	if src.Devices != nil {
		dst.Devices = maps.Clone(src.Devices)
	}

	// Deep-copy registered passkeys and each credential's transports slice.
	if len(src.WebAuthn.Passkeys) > 0 {
		dst.WebAuthn.Passkeys = make([]config.PasskeyRecord, len(src.WebAuthn.Passkeys))
		for i, pk := range src.WebAuthn.Passkeys {
			pk.Transports = slices.Clone(pk.Transports)
			dst.WebAuthn.Passkeys[i] = pk
		}
	}

	// Deep-copy OAuth grants and each grant's rotated refresh token hashes slice.
	if len(src.OAuth.Grants) > 0 {
		dst.OAuth.Grants = make([]config.OAuthGrant, len(src.OAuth.Grants))
		for i, g := range src.OAuth.Grants {
			g.RotatedRefreshTokenHashes = slices.Clone(g.RotatedRefreshTokenHashes)
			dst.OAuth.Grants[i] = g
		}
	}
	return dst
}
