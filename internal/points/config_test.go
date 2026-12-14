package points

import "testing"

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	cases := []struct {
		name string
		got  any
		want any
	}{
		{"invite_reward_female", cfg.InviteRewardFemale, 20},
		{"invite_reward_male", cfg.InviteRewardMale, 15},
		{"invite_confirm_days", cfg.InviteConfirmDays, 7},
		{"assist_min", cfg.AssistMin, 10},
		{"assist_max", cfg.AssistMax, 50},
		{"assist_activity_cap", cfg.AssistActivityCap, 50},
		{"redeem_real_like", cfg.RedeemRealLike, 20},
		{"redeem_priority_signup", cfg.RedeemPrioritySignup, 30},
		{"redeem_wish", cfg.RedeemWish, 30},
		{"redeem_matchmaker", cfg.RedeemMatchmaker, 50},
		{"priority_ratio", cfg.PriorityRatio, 0.3},
		{"priority_cancel_hours", cfg.PriorityCancelHours, 48},
		{"matchmaker_deadline", cfg.MatchmakerDeadline, 14},
		{"matchmaker_condition_max", cfg.MatchmakerConditionMax, 200},
		{"daily_praise_limit", cfg.DailyPraiseLimit, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("default %s = %v, want %v", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestConfigSpecsMatchDefaults(t *testing.T) {
	cfg := DefaultConfig()
	values := cfg.Values()
	if len(values) != len(configSpecs) {
		t.Fatalf("Values() has %d keys, want %d specs", len(values), len(configSpecs))
	}
	seen := make(map[string]bool, len(configSpecs))
	for _, spec := range configSpecs {
		if spec.key == "" || spec.label == "" {
			t.Fatalf("spec has empty key/label: %+v", spec)
		}
		if seen[spec.key] {
			t.Fatalf("duplicate spec key %q", spec.key)
		}
		seen[spec.key] = true
		if _, ok := configSpecByKey[spec.key]; !ok {
			t.Fatalf("spec %q missing from key index", spec.key)
		}
		if spec.min > spec.max {
			t.Fatalf("spec %q min %v > max %v", spec.key, spec.min, spec.max)
		}
		def := cfg.valueFor(spec.key)
		switch spec.kind {
		case configFloat:
			if def != spec.floatDef {
				t.Fatalf("spec %q default %v, DefaultConfig %v", spec.key, spec.floatDef, def)
			}
			if spec.floatDef < spec.min || spec.floatDef > spec.max {
				t.Fatalf("spec %q default outside [%v,%v]", spec.key, spec.min, spec.max)
			}
		default:
			if def != spec.intDef {
				t.Fatalf("spec %q default %v, DefaultConfig %v", spec.key, spec.intDef, def)
			}
			if spec.intDef < int(spec.min) || spec.intDef > int(spec.max) {
				t.Fatalf("spec %q default outside [%v,%v]", spec.key, spec.min, spec.max)
			}
		}
		if values[spec.key] != def {
			t.Fatalf("Values()[%q] = %v, want %v", spec.key, values[spec.key], def)
		}
	}
	if got := values["not_a_setting"]; got != nil {
		t.Fatalf("unknown key in Values() = %v, want nil", got)
	}
}

func TestApplyOverride(t *testing.T) {
	base := DefaultConfig()
	with := func(mutate func(*Config)) Config {
		cfg := base
		mutate(&cfg)
		return cfg
	}
	cases := []struct {
		name        string
		key         string
		raw         string
		want        Config
		wantApplied bool
	}{
		{
			name: "integer override", key: "invite_confirm_days", raw: "3",
			want: with(func(c *Config) { c.InviteConfirmDays = 3 }), wantApplied: true,
		},
		{
			name: "surrounding whitespace", key: "invite_confirm_days", raw: " 7 ",
			want: base, wantApplied: true,
		},
		{
			name: "float ratio", key: "priority_ratio", raw: "0.45",
			want: with(func(c *Config) { c.PriorityRatio = 0.45 }), wantApplied: true,
		},
		{
			name: "legacy float text for int field", key: "redeem_wish", raw: "35.0",
			want: with(func(c *Config) { c.RedeemWish = 35 }), wantApplied: true,
		},
		{
			name: "fractional integer truncates", key: "invite_reward_female", raw: "20.9",
			want: with(func(c *Config) { c.InviteRewardFemale = 20 }), wantApplied: true,
		},
		{
			// The old config marked an unreadable value as applied after
			// falling back to the default; Describe relies on that flag.
			name: "unparseable falls back", key: "redeem_wish", raw: "not-a-number",
			want: base, wantApplied: true,
		},
		{
			name: "negative out of range", key: "redeem_wish", raw: "-1",
			want: base, wantApplied: false,
		},
		{
			name: "ratio above one", key: "priority_ratio", raw: "1.5",
			want: base, wantApplied: false,
		},
		{
			name: "upper bound is inclusive", key: "priority_cancel_hours", raw: "8760",
			want: with(func(c *Config) { c.PriorityCancelHours = 8760 }), wantApplied: true,
		},
		{
			name: "above upper bound", key: "priority_cancel_hours", raw: "8761",
			want: base, wantApplied: false,
		},
		{
			name: "unknown key", key: "not_a_setting", raw: "1",
			want: base, wantApplied: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, applied := ApplyOverride(tc.key, tc.raw, base)
			if applied != tc.wantApplied {
				t.Fatalf("applied = %v, want %v", applied, tc.wantApplied)
			}
			if got != tc.want {
				t.Fatalf("config = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDescribe(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RedeemWish = 45
	items := Describe(cfg, map[string]bool{"redeem_wish": true})
	if len(items) != len(configSpecs) {
		t.Fatalf("Describe returned %d items, want %d", len(items), len(configSpecs))
	}
	byKey := make(map[string]ConfigItem, len(items))
	for _, item := range items {
		if _, dup := byKey[item.Key]; dup {
			t.Fatalf("duplicate describe key %q", item.Key)
		}
		byKey[item.Key] = item
	}
	for _, spec := range configSpecs {
		item, ok := byKey[spec.key]
		if !ok {
			t.Fatalf("Describe missing spec %q", spec.key)
		}
		if item.Label != spec.label {
			t.Fatalf("label for %q = %q, want %q", spec.key, item.Label, spec.label)
		}
		if item.Value != cfg.valueFor(spec.key) {
			t.Fatalf("value for %q = %v, want %v", spec.key, item.Value, cfg.valueFor(spec.key))
		}
		if spec.kind == configFloat {
			if item.Default != spec.floatDef || item.Min != spec.min || item.Max != spec.max {
				t.Fatalf("float spec %q describe = %+v", spec.key, item)
			}
		} else if item.Default != spec.intDef || item.Min != int(spec.min) || item.Max != int(spec.max) {
			t.Fatalf("int spec %q describe = %+v", spec.key, item)
		}
	}
	wish := byKey["redeem_wish"]
	if !wish.Overridden || wish.Value != 45 {
		t.Fatalf("override state for redeem_wish = %+v", wish)
	}
	if byKey["priority_ratio"].Overridden {
		t.Fatal("priority_ratio must not report overridden")
	}
}
