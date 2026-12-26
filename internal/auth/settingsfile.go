package auth

// FixTokenDays has TokenDays be days, as the settings file says, over what is
// saved. 0 leaves the saved one.
func (a *Authenticator) FixTokenDays(days int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokenDays = days
}
