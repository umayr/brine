package hostdeploy

// BaseReason is the reason an agent from before a code existed would have
// reported. Dill reports "secret_unavailable" and "data_left_behind" for what
// it used to call "invalid_config", with the same detail, and a client that
// treats an invalid recipe one way treats them that way too. Any other reason,
// known or not, is its own base: it stays a refusal, shown with its detail.
func BaseReason(reason string) string {
	switch reason {
	case "secret_unavailable", "data_left_behind":
		return "invalid_config"
	}
	return reason
}
