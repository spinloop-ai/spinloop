# Spec Delta

## ADDED Requirements

### Requirement: Prompt progress row

Where a reading carries a current prompt-processing progress — an
engine processing a prompt, whatever it is doing this second — every
surface that draws the resource series SHALL additionally draw a
`Prompt` row beneath them. The row's figure is the progress as an
integer percent, with the estimated time remaining beside it where an
estimate exists (~1m 12s left).

#### Scenario: Prompt row with its sparkline

- **WHEN** bar format renders a reading whose history carries progress
  points
- **THEN** the output includes a `Prompt` row whose glyphs are the
  retained progress points starting in the same column as the other
  sparklines and whose trailing figure is the current percent

#### Scenario: An estimate is marked as one

- **WHEN** a reading carries a prompt progress with an estimated time
  remaining
- **THEN** the `Prompt` row shows the estimate as `~<duration> left`

#### Scenario: No estimate, no estimate

- **WHEN** a reading carries a prompt progress with no estimate yet
- **THEN** the `Prompt` row shows the percent alone, with no time
  remaining

#### Scenario: A figure with no history still draws

- **WHEN** the gauge format renders a running reading with a current
  prompt progress and no retained progress points
- **THEN** the output includes a `Prompt` row carrying the percent
  figure at the column the gauges start, with no sparkline

#### Scenario: No current progress, no row

- **WHEN** a reading's current figures carry no prompt progress — an
  engine between prompts, one that reports none, or a daemon that
  predates the figure — even where its retained history holds progress
  points
- **THEN** the output draws no `Prompt` row

### Requirement: The prompt sparkline SHALL scale against 100%

The prompt sparkline SHALL scale its glyph heights against the true
ceiling of the figure — 100 percent — and every point SHALL appear in
the terminal's default colour whatever its height: a prompt nearly
done is not a pressure to flag, and the 80/90% thresholds belong to
utilisation percentages. Where the surface draws no history — the
gauge format, the table format, a gauge-mode dashboard tile — the row
SHALL carry the figure alone, at the column the gauges start.

#### Scenario: Progress at its ceiling draws the heaviest glyph

- **WHEN** a prompt history's window holds progress points up to 100
  percent
- **THEN** the 100 percent point draws the heaviest grade the sparkline
  draws, and a point at 25 percent draws one far lighter
