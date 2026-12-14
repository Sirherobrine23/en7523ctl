package webserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"

	"sirherobrine23.com.br/airoha_en7523/en7523ctl/internal/tftpd"
)

func (s *Server) handleNetbootStatus(w http.ResponseWriter, r *http.Request) {
	if s.netboot == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "netboot server is not running"})
		return
	}
	writeJSON(w, http.StatusOK, s.netboot.Status())
}

func (s *Server) handleNetbootSetFile(w http.ResponseWriter, r *http.Request) {
	if s.netboot == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "netboot server is not running"})
		return
	}

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "application/json") {
		var req struct {
			File string `json:"file"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "invalid JSON body: " + err.Error()})
			return
		}
		file := strings.TrimSpace(req.File)
		if file == "" {
			writeJSON(w, http.StatusBadRequest, apiError{Error: "file must not be empty"})
			return
		}

		// Clear any previous temporary override for the same name before checking
		// disk resolution, or verify that the requested filename exists in TFTP.
		if s.tftp != nil {
			if _, err := s.tftp.Find(file); err != nil {
				status := http.StatusBadRequest
				if errors.Is(err, os.ErrNotExist) {
					status = http.StatusNotFound
				}
				writeJSON(w, status, apiError{Error: "tftp lookup failed: " + err.Error()})
				return
			}
		}

		prevName, prevTemp := s.netboot.SetBootFile(file, false)
		if prevTemp && prevName != "" && s.tftp != nil {
			s.tftp.ClearOverride(prevName)
		}
		writeJSON(w, http.StatusOK, s.netboot.Status())
		return
	}

	// Binary upload mode: store the payload in a daemon-owned temporary file
	// served by tftpd without touching tftp.root or config.json.
	if s.tftp == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "tftp server is not running; cannot serve uploaded temporary file"})
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, apiError{Error: "query parameter name is required for file upload"})
		return
	}

	cleanName, _, err := s.tftp.SetTempOverride(name, r.Body, s.cfg.MaxUploadBytes)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, tftpd.ErrOverrideTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeJSON(w, status, apiError{Error: err.Error()})
		return
	}

	prevName, prevTemp := s.netboot.SetBootFile(cleanName, true)
	if prevTemp && prevName != "" && prevName != cleanName {
		s.tftp.ClearOverride(prevName)
	}
	writeJSON(w, http.StatusOK, s.netboot.Status())
}

func (s *Server) handleNetbootResetFile(w http.ResponseWriter, r *http.Request) {
	if s.netboot == nil {
		writeJSON(w, http.StatusServiceUnavailable, apiError{Error: "netboot server is not running"})
		return
	}
	prevName, prevTemp := s.netboot.ResetBootFile()
	if prevTemp && prevName != "" && s.tftp != nil {
		s.tftp.ClearOverride(prevName)
	}
	writeJSON(w, http.StatusOK, s.netboot.Status())
}
