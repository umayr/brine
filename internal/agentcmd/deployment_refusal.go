package agentcmd

import (
	"encoding/json"
	"net/http"
)

// A coded refusal is returned only from a point that is strictly before the
// durable reservation of the request ID and before any engine mutation, so
// nothing started and nothing was recorded for that ID. Every other non-200
// reply stays uncoded and clients must treat it as unknown.
var refusalMessages = map[string]string{
	"BUSY":               "another deployment operation is in progress",
	"STALE_REVIEW":       "the reviewed selection no longer matches the target",
	"REVIEW_UNAVAILABLE": "the review could not be reproduced before admission",
	"NOT_ELIGIBLE":       "the stack is not eligible for this operation",
}

type deploymentRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Effects string `json:"effects"`
}

// refuseNotAdmitted writes the structured body with the given status. Callers
// must only use it where admission provably had not begun.
func refuseNotAdmitted(w http.ResponseWriter, status int, code string) {
	message, ok := refusalMessages[code]
	if !ok {
		panic("unknown refusal code " + code)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]deploymentRefusal{"refused": {Code: code, Message: message, Effects: "none"}})
}
