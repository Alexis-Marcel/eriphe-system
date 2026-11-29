package main

import (
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"strings"
)

// The workspace's side of a message's files (message_files.go): the
// files the bar sends with a message (web/espace/src/orb/Bar.tsx). Each
// becomes a file node, which the node's page shows (web_media.go).

// messageFiles reads the files of a multipart message, if it is one.
func (w *web) messageFiles(r *http.Request) ([]*multipart.FileHeader, error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return nil, nil
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return nil, err
	}
	// The server removes the parts kept on disk once the message is handled.
	return r.MultipartForm.File["files"], nil
}

// sendError tells me, in my language, why a message was not sent.
func (w *web) sendError(rw http.ResponseWriter, r *http.Request, err error) {
	lang := w.lang(r)
	var bad errFile
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &bad):
		msg := tr(lang, bad.key)
		if strings.Contains(msg, "%") {
			msg = fmt.Sprintf(msg, bad.name)
		}
		code := http.StatusBadRequest
		if bad.key == "chat.file.toobig" {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(rw, msg, code)
	case errors.As(err, &tooBig):
		http.Error(rw, tr(lang, "chat.file.toomuch"), http.StatusRequestEntityTooLarge)
	default:
		http.Error(rw, "invalid message", http.StatusBadRequest)
	}
}
