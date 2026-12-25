package web

// editorPages change a stack's files, here and with its Git remote.
type editorPages struct {
	*Handler
	schemas schemaCache
}

func (h *editorPages) routes(r router) {
	r.short.Get("/stacks/{name}/edit", h.stackEditor)
	// What the editor knows of the schema version that a file amends.
	r.short.Get("/web/editor/schema", h.editorSchema)
	r.short.Put("/web/stacks/{name}", h.stackUpdate)
	r.short.Post("/web/stacks/{name}/validate", h.stackValidate)
	r.short.Post("/web/stacks/{name}/validate/saved", h.stackValidateSaved)
	r.short.Post("/web/stacks/{name}/fmt", h.stackFmt)
	r.short.Post("/web/stacks/{name}/files", h.stackFileCreate)
	r.short.Post("/web/stacks/{name}/files/upload", h.stackFileUpload)
	r.short.Get("/web/stacks/{name}/download", h.stackFileDownload)
	r.short.Put("/web/stacks/{name}/files/{filename}", h.stackFileUpdate)
	r.short.Delete("/web/stacks/{name}/files/{filename}", h.stackFileDelete)
	r.short.Post("/web/stacks/{name}/entrypoint", h.stackSetEntrypoint)
	r.short.Put("/web/stacks/{name}/git", h.stackGitUpdateSource)
	r.long.Post("/web/stacks/{name}/git/pull", h.stackGitPull)
	r.long.Post("/web/stacks/{name}/git/remote", h.stackGitRemoteReview)
	r.long.Post("/web/stacks/{name}/git/remote/apply", h.stackGitRemoteApply)
}
