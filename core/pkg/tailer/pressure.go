package tailer

// pressureLevelFor maps a context utilization percentage onto its pressure
// level: the thresholds ComputeContextUtilization applies to a token-derived
// percentage, and computeContextUtilization to one an agent reports itself.
func pressureLevelFor(utilizationPercentage float64) string {
	switch {
	case utilizationPercentage >= 90:
		return "critical"
	case utilizationPercentage >= 80:
		return "warning"
	case utilizationPercentage >= 60:
		return "caution"
	default:
		return "safe"
	}
}
