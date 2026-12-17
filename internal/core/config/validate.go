package config

// Validate checks a config for the problems that do not depend on how it was
// decoded: required values, ranges, level names and references. It is the
// one validation function, used by Parse (the file loader and the check
// command) and by the control API on a full candidate config.
//
// Range checks are the load-time ones: thresholds must be finite numbers and
// durations greater than zero. Clamping a power limit to the range the card
// allows happens at action time, not here. Per-plugin fields inside output
// and action blocks belong to the plugin host; Validate checks only their
// type name and the names of the environment variables they refer to.
//
// On failure the error is an Errors value that lists every problem found.
func Validate(c *Config) error {
	var e errs
	if c == nil {
		e.add("", 0, "no config")
		return e.err()
	}

	if c.Version != SchemaVersion {
		e.add("version", 0, "unsupported version %d, this build reads version %d", c.Version, SchemaVersion)
	}
	validateSources(&e, c.Sources)
	validateRules(&e, c.Rules)
	validateLevels(&e, c.Levels)
	for i, b := range c.Outputs {
		validateBlock(&e, index("outputs", i), b)
	}
	validateTargets(&e, c.Targets)
	validateSettings(&e, c.Settings)
	return e.err()
}

func validateSources(e *errs, sources []RawBlock) {
	if len(sources) == 0 {
		e.add("sources", 0, "required: list at least one source")
	}
	seen := map[string]bool{}
	for i, s := range sources {
		p := index("sources", i)
		switch {
		case s.Type == "":
			e.add(p, 0, "must be a source name")
		case seen[s.Type]:
			e.add(p, 0, "duplicate source %q", s.Type)
		}
		seen[s.Type] = true
		if s.Raw != nil {
			validateBlock(e, p, s)
		}
	}
}

func validateRules(e *errs, rules []Rule) {
	if len(rules) == 0 {
		e.add("rules", 0, "required: list at least one rule")
	}
	for i, r := range rules {
		p := index("rules", i)
		requireMetric(e, field(p, "metric"), r.Metric)
		requireFinite(e, field(p, "above"), r.Above)
		requirePositive(e, field(p, "for"), int64(r.For))

		switch {
		case r.Level == "":
			e.add(field(p, "level"), 0, "required: one of %s", levelList())
		case r.Level.Rank() == 0:
			e.add(field(p, "level"), 0, "unknown level %q, the levels are %s", r.Level, levelList())
		}
		if r.AtLevel != "" {
			switch {
			case r.AtLevel.Rank() == 0:
				e.add(field(p, "at_level"), 0, "unknown level %q, the levels are %s", r.AtLevel, levelList())
			case r.Level.Rank() != 0 && r.AtLevel.Rank() >= r.Level.Rank():
				e.add(field(p, "at_level"), 0, "must be lower than level %q", r.Level)
			}
		}
		for j, cond := range r.And {
			cp := index(field(p, "and"), j)
			requireMetric(e, field(cp, "metric"), cond.Metric)
			requireFinite(e, field(cp, "above"), cond.Above)
		}
		if r.HardTrip && r.Level != LevelPoweroff {
			e.add(field(p, "hard_trip"), 0, "only a rule for level %q can be a hard trip", LevelPoweroff)
		}
	}
}

func validateLevels(e *errs, levels Levels) {
	last := 0
	for i, l := range levels {
		p := field("levels", string(l.Name))
		rank := l.Name.Rank()
		switch {
		case rank == 0:
			e.add(index("levels", i), 0, "unknown level %q, the levels are %s", l.Name, levelList())
			continue
		case rank == last:
			e.add(p, 0, "duplicate level")
		case rank < last:
			e.add(p, 0, "out of order, the levels are %s", levelList())
		}
		last = max(last, rank)
		for j, a := range l.Actions {
			ap := index(field(p, "actions"), j)
			validateBlock(e, ap, a)
			if _, _, err := SplitTimeout(a.Raw); err != nil {
				e.add(field(ap, TimeoutKey), 0, "%v", err)
			}
		}
	}
}

// validateBlock checks the parts of a plugin block that core owns: the type
// name, the block's YAML (no duplicate keys, no alias cycles), and that every
// *_env key, at any depth, names an environment variable.
func validateBlock(e *errs, path string, b RawBlock) {
	if b.Type == "" {
		e.add(field(path, "type"), 0, "required: the plugin name")
		return
	}
	refs, ok := inspectBlock(e, path, b)
	if !ok {
		return
	}
	for _, r := range refs {
		if !validEnvName(r.Var) {
			e.add(r.Path, 0, "must name an environment variable, such as %s", "TG_TOKEN")
		}
	}
}

func validateTargets(e *errs, t Targets) {
	include := validateTargetList(e, "targets.include", t.Include)
	validateTargetList(e, "targets.exclude", t.Exclude)
	for i, tg := range t.Exclude {
		if include[tg] {
			e.add(index("targets.exclude", i), 0, "%s %d is also in targets.include", tg.Type, tg.ID)
		}
	}
}

func validateTargetList(e *errs, path string, list []Target) map[Target]bool {
	seen := map[Target]bool{}
	for i, tg := range list {
		p := index(path, i)
		if tg.Type != TargetLXC && tg.Type != TargetVM {
			e.add(field(p, "type"), 0, "must be %q or %q, got %q", TargetLXC, TargetVM, tg.Type)
		}
		if tg.ID <= 0 {
			e.add(field(p, "id"), 0, "must be a workload ID greater than 0")
		}
		if seen[tg] {
			e.add(p, 0, "duplicate target %s %d", tg.Type, tg.ID)
		}
		seen[tg] = true
	}
	return seen
}

func validateSettings(e *errs, s Settings) {
	if s.SampleInterval < MinSampleInterval || s.SampleInterval > MaxSampleInterval {
		e.add("settings.sample_interval", 0, "must be a duration from %s to %s", MinSampleInterval, MaxSampleInterval)
	}
	requireMetric(e, "settings.recovery.metric", s.Recovery.Metric)
	requireFinite(e, "settings.recovery.below", s.Recovery.Below)
	requirePositive(e, "settings.recovery.window", int64(s.Recovery.Window))

	if s.Latch.Trips < 1 {
		e.add("settings.latch.trips", 0, "must be at least 1")
	}
	requirePositive(e, "settings.latch.window", int64(s.Latch.Window))

	requirePositive(e, "settings.poweroff.countdown", int64(s.Poweroff.Countdown))
	requirePositive(e, "settings.poweroff.hard_trip_countdown", int64(s.Poweroff.HardTripCountdown))
	requirePositive(e, "settings.poweroff.cancel_holdoff", int64(s.Poweroff.CancelHoldoff))
}

func requireMetric(e *errs, path, metric string) {
	if metric == "" {
		e.add(path, 0, "required: a metric name")
	}
}

func requireFinite(e *errs, path string, f float64) {
	if !finite(f) {
		e.add(path, 0, "must be a finite number")
	}
}

func requirePositive(e *errs, path string, d int64) {
	if d <= 0 {
		e.add(path, 0, "must be a duration greater than 0")
	}
}
