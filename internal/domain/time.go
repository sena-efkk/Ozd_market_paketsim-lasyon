package domain

import "time"

// TR is Turkey's fixed UTC+03 offset.
//
// Turkey has observed no DST since 2016, so a fixed zone is correct rather than
// a shortcut -- and it removes any tzdata dependency, which keeps a run
// identical across machines. Branch opening hours are expressed in this zone,
// which is why it belongs to the domain rather than to the simulator.
var TR = time.FixedZone("+03", 3*60*60)

// DefaultStart is the epoch every scenario begins at: Monday 2026-08-24, 08:00.
// Fixed, because a wall-clock start would make two runs of the same seed
// diverge.
var DefaultStart = time.Date(2026, 8, 24, 8, 0, 0, 0, TR)
