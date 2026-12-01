package db

import (
	"testing"
)

// Regression: the strategy parser used to drop every hedge field, so the
// dashboard's hedgeEnabled/hedgeDelayMs/hedgeMaxAttempts never reached the
// routing code and the derived defaults always won — silently. Every hedge
// knob must survive the parse, pointer semantics included (an explicit
// false/zero is a decision, not an absence).
func TestParseSettingsCarriesHedgeStrategyKnobs(t *testing.T) {
	s, ok := parseSettings(`{"providerStrategies":{"dahl":{
		"hedgeEnabled":false,
		"hedgeDelayMs":120,
		"hedgeMaxAttempts":4,
		"hedgeAdmissionMs":-1
	}}}`)
	if !ok {
		t.Fatal("parseSettings rejected a valid settings row")
	}
	strat, ok := s.ProviderStrategies["dahl"]
	if !ok {
		t.Fatal("dahl strategy missing after parse")
	}
	if strat.HedgeEnabled == nil || *strat.HedgeEnabled {
		t.Error("hedgeEnabled=false must parse as an explicit false, not an absence")
	}
	if strat.HedgeDelayMs != 120 {
		t.Errorf("hedgeDelayMs = %d, want 120", strat.HedgeDelayMs)
	}
	if strat.HedgeMaxAttempts != 4 {
		t.Errorf("hedgeMaxAttempts = %d, want 4", strat.HedgeMaxAttempts)
	}
	if strat.HedgeAdmissionMs == nil || *strat.HedgeAdmissionMs != -1 {
		t.Error("hedgeAdmissionMs=-1 must parse as an explicit -1 (budget off)")
	}
}
