package store

import (
	"maps"
	"slices"

	"github.com/blkhole-sh/blkhole/internal/config"
)

func cloneGlobalConfig(src *config.GlobalConfig) *config.GlobalConfig {
	if src == nil {
		return nil
	}
	dst := &config.GlobalConfig{
		Settings: src.Settings,
		Baseline: slices.Clone(src.Baseline),
	}
	if src.Settings.LogRetentionDays != nil {
		v := *src.Settings.LogRetentionDays
		dst.Settings.LogRetentionDays = &v
	}
	if src.Lists != nil {
		dst.Lists = make(map[string]config.ListDef, len(src.Lists))
		for k, v := range src.Lists {
			dst.Lists[k] = cloneListDef(v)
		}
	}
	return dst
}

func cloneUserConfig(src *config.UserConfig) *config.UserConfig {
	if src == nil {
		return nil
	}
	dst := &config.UserConfig{
		Settings: src.Settings,
	}
	if src.Settings.Logging != nil {
		v := *src.Settings.Logging
		dst.Settings.Logging = &v
	}
	if src.Devices != nil {
		dst.Devices = maps.Clone(src.Devices)
	}
	if src.Lists != nil {
		dst.Lists = make(map[string]config.ListDef, len(src.Lists))
		for k, v := range src.Lists {
			dst.Lists[k] = cloneListDef(v)
		}
	}
	if src.Baseline != nil {
		cp := slices.Clone(*src.Baseline)
		if cp == nil {
			cp = []string{}
		}
		dst.Baseline = &cp
	}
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

func cloneListDef(src config.ListDef) config.ListDef {
	return config.ListDef{
		Source: src.Source,
		Block:  slices.Clone(src.Block),
		Allow:  slices.Clone(src.Allow),
	}
}

func cloneUserAuth(src *config.UserAuth) *config.UserAuth {
	if src == nil {
		return nil
	}
	dst := &config.UserAuth{
		MCPToken: src.MCPToken,
		WebAuthn: config.WebAuthnAuth{
			UserID: src.WebAuthn.UserID,
		},
	}
	if src.Devices != nil {
		dst.Devices = maps.Clone(src.Devices)
	}
	if len(src.WebAuthn.Passkeys) > 0 {
		dst.WebAuthn.Passkeys = make([]config.PasskeyRecord, len(src.WebAuthn.Passkeys))
		for i, pk := range src.WebAuthn.Passkeys {
			pk.Transports = slices.Clone(pk.Transports)
			dst.WebAuthn.Passkeys[i] = pk
		}
	}
	return dst
}
