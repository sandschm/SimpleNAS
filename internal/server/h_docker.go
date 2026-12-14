package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"simplenas/internal/docker"
)

// Time limits of the Docker actions started from the UI. They run on even
// when the browser gives up (bg): a half finished stack is worse than a
// late answer.
const (
	composeDeployTimeout = 20 * time.Minute // "up" pulls the images of a new project
	composeRemoveTimeout = 5 * time.Minute
	imagePruneTimeout    = 10 * time.Minute
)

func (s *Server) dockerAvailable(w http.ResponseWriter) bool {
	if s.docker.Available() {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "docker_unavailable", "docker is not available (socket missing)")
	return false
}

// composeFail answers a failed compose step with its log: a file compose
// rejected is the caller's mistake (400 invalid_compose), everything else a
// failed command (500 compose_failed).
func (s *Server) composeFail(w http.ResponseWriter, err error, project string) {
	var ue *docker.UpdateError
	if !errors.As(err, &ue) {
		fail(w, err)
		return
	}
	s.log.Warn("compose step failed", "project", project, "step", ue.Step, "err", ue.Err)
	if ue.Step == "config" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "docker compose rejected the file", "code": "invalid_compose", "log": ue.Output})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error(), "code": "compose_failed", "log": ue.Output})
}

// handleDockerDeployProject deploys a compose file. POST /docker/projects
// {name, compose, env} creates a project; PUT /docker/projects/{name}/compose
// {compose, env} replaces the files of one deployed here. Both validate the
// file, store it in the compose directory and run `up -d --remove-orphans`.
// Answers {ok, log, name}.
func (s *Server) handleDockerDeployProject(w http.ResponseWriter, r *http.Request) {
	if !s.dockerAvailable(w) {
		return
	}
	var body struct {
		Name    string `json:"name"`
		Compose string `json:"compose"`
		Env     string `json:"env"`
	}
	if !decode(w, r, &body) {
		return
	}
	create := r.Method == http.MethodPost
	if !create {
		body.Name = r.PathValue("name")
	}
	ctx, cancel := context.WithTimeout(bg(r), composeDeployTimeout)
	defer cancel()
	s.log.Info("compose deploy started", "project", body.Name, "new", create, "user", principalFrom(r).Username)
	log, err := s.docker.DeployProject(ctx, docker.DeployInput{Name: body.Name, Compose: body.Compose, Env: body.Env, Create: create})
	if err != nil {
		s.composeFail(w, err, body.Name)
		return
	}
	s.log.Info("compose deploy finished", "project", body.Name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": log, "name": body.Name})
}

// handleDockerProjectFiles returns compose.yaml and .env of a project
// deployed from the UI.
func (s *Server) handleDockerProjectFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.docker.ReadProject(r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, files)
}

// handleDockerRemoveProject runs `docker compose down` for a project
// deployed from the UI. Query: volumes=1 also deletes its named volumes,
// files=1 deletes compose.yaml and .env.
func (s *Server) handleDockerRemoveProject(w http.ResponseWriter, r *http.Request) {
	if !s.dockerAvailable(w) {
		return
	}
	name := r.PathValue("name")
	q := r.URL.Query()
	opts := docker.RemoveOptions{Volumes: q.Get("volumes") == "1", DeleteFiles: q.Get("files") == "1"}
	ctx, cancel := context.WithTimeout(bg(r), composeRemoveTimeout)
	defer cancel()
	s.log.Info("compose project removal started", "project", name, "volumes", opts.Volumes, "files", opts.DeleteFiles, "user", principalFrom(r).Username)
	log, err := s.docker.RemoveProject(ctx, name, opts)
	if err != nil {
		s.composeFail(w, err, name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "log": log})
}

// handleDockerImages lists the local images with the containers using them.
func (s *Server) handleDockerImages(w http.ResponseWriter, r *http.Request) {
	if !s.docker.Available() {
		writeJSON(w, http.StatusOK, map[string]any{"available": false, "images": []docker.Image{}, "unused": docker.ImageUsage{}})
		return
	}
	images, err := s.docker.ListImages(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	var total int64
	for _, img := range images {
		total += img.Size
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "images": images, "total_size": total, "unused": docker.Unused(images)})
}

// handleDockerRemoveImage deletes one image no container uses.
func (s *Server) handleDockerRemoveImage(w http.ResponseWriter, r *http.Request) {
	if !s.dockerAvailable(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.docker.RemoveImage(bg(r), id); err != nil {
		fail(w, err)
		return
	}
	s.log.Info("docker image removed", "image", id, "user", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleDockerPruneImages deletes every image no container uses.
func (s *Server) handleDockerPruneImages(w http.ResponseWriter, r *http.Request) {
	if !s.dockerAvailable(w) {
		return
	}
	ctx, cancel := context.WithTimeout(bg(r), imagePruneTimeout)
	defer cancel()
	res, err := s.docker.PruneImages(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	s.log.Info("unused docker images removed", "removed", res.Removed, "reclaimed", res.Reclaimed, "user", principalFrom(r).Username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": res.Removed, "reclaimed": res.Reclaimed})
}
