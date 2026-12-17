package audit

// The Hosts pages add two state-changing routes. They are listed here, beside
// the main table, so that the table itself stays untouched.
func init() {
	Routes["POST /hosts/join"] = Rule{"host.join.create", nil}
	Routes["POST /hosts/{id}/revoke"] = Rule{"host.revoke", []string{"id"}}
}
