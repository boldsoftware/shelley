package server

import (
	"database/sql"
	"errors"
	"io/fs"
	"math"
	"net/http"
	"path"
)

// handleDownload serves the regular file at an absolute path as an
// attachment, of any size: on the conversation's VM for conversation_id of
// a VM conversation, else on this host. It lets a client save a file its
// user opened by path, one no message links (see handleMessageDownload).
// The owner has a shell here, so this grants nothing new; the file is never
// shown on Shelley's origin.
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if !path.IsAbs(p) {
		http.Error(w, "absolute path required", http.StatusBadRequest)
		return
	}
	var (
		f   *messageFile
		err error
	)
	vm, vmErr := s.db.GetConversationVM(r.Context(), r.URL.Query().Get("conversation_id"))
	switch {
	case r.URL.Query().Get("conversation_id") == "", errors.Is(vmErr, sql.ErrNoRows):
		hf, fi, herr := openHostFile("", p)
		if err = herr; err == nil {
			f = &messageFile{hf, fi.Name(), fi.Size(), fi.ModTime()}
		}
	case vmErr != nil:
		err = vmErr
	default:
		f, err = s.openVMFile(r.Context(), vm, "", p, math.MaxInt64)
	}
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		http.Error(w, "file not found", http.StatusNotFound)
		return
	default:
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer f.Close()
	serveAttachment(w, f)
}
