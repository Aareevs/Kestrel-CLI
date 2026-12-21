package api

// PreflightCheck is one thing `kestrel preflight` looked at for one service.
type PreflightCheck struct {
	Service string      `json:"service"`
	Name    string      `json:"name"` // command | script | dependencies | port | env | env-file | docker | host
	Status  CheckStatus `json:"status"`
	Message string      `json:"message"`
	Hint    string      `json:"hint,omitempty"`
}

// PreflightReport is the output of `kestrel preflight`: whether the services in
// kestrel.yaml can be started here, checked without starting anything.
type PreflightReport struct {
	SchemaVersion int              `json:"schema_version"`
	OK            bool             `json:"ok"` // false if any check failed (warnings don't count)
	Services      int              `json:"services"`
	Checks        []PreflightCheck `json:"checks"`
}
