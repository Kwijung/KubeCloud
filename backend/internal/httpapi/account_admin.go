package httpapi

import (
	"crypto/rand"
	"errors"
	"log"
	"math/big"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

func (a *accounts) registerAdmin(router chi.Router) {
	const users, projects = "/api/v1/admin/users", "/api/v1/admin/projects"
	router.Get(users, a.listUsers)
	router.Post(users, a.createUser)
	router.Patch(users+"/{userID}", a.updateUser)
	router.Delete(users+"/{userID}", a.deleteUser)
	router.Post(users+"/{userID}/reset-password", a.resetPassword)
	router.Get(projects, a.listProjectSummaries)
	router.Post(projects, a.createProject)
	router.Get(projects+"/{projectID}", a.getProject)
	router.Patch(projects+"/{projectID}", a.updateProject)
	router.Delete(projects+"/{projectID}", a.deleteProject)
	router.Get(projects+"/{projectID}/members", a.listMembers)
	router.Post(projects+"/{projectID}/members", a.addMembers)
	router.Delete(projects+"/{projectID}/members/{userID}", a.removeMember)
}

// temporaryPassword is three groups of four without characters that look alike, about 69 bits.
func temporaryPassword() string {
	const letters = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var b strings.Builder
	for i := range 12 {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(letters)))) // never fails
		b.WriteByte(letters[n.Int64()])
	}
	return b.String()
}

// cleanName trims a name in place and says whether it is one.
func cleanName(name *string) bool {
	*name = strings.TrimSpace(*name)
	return *name != "" && utf8.RuneCountInString(*name) <= 64
}

func cleanDescription(description *string) bool {
	*description = strings.TrimSpace(*description)
	return utf8.RuneCountInString(*description) <= 200
}

func invalidUser(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "INVALID_USER", message)
}

func invalidProject(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, "INVALID_PROJECT", message)
}

var errProjectLeftovers = errors.New("the cluster still has something of the project")

const (
	nameRule        = "name must have 1-64 characters"
	descriptionRule = "description must have at most 200 characters"
	roleRule        = "role must be admin or user"
)

func writeAccountError(w http.ResponseWriter, what string, err error, missing string) {
	switch {
	case errors.Is(err, storepkg.ErrNotFound) && missing == "project":
		writeError(w, http.StatusNotFound, "PROJECT_NOT_FOUND", "project was not found")
	case errors.Is(err, storepkg.ErrNotFound):
		writeError(w, http.StatusNotFound, "USER_NOT_FOUND", "user was not found")
	case errors.Is(err, storepkg.ErrLastAdmin):
		writeError(w, http.StatusConflict, "LAST_ADMIN", err.Error())
	case errors.Is(err, storepkg.ErrUserIDTaken):
		writeError(w, http.StatusConflict, "USER_ID_TAKEN", err.Error())
	case errors.Is(err, storepkg.ErrUserIDRetired):
		writeError(w, http.StatusConflict, "USER_ID_RETIRED", err.Error())
	case errors.Is(err, storepkg.ErrUserActive):
		writeError(w, http.StatusConflict, "USER_ACTIVE", err.Error())
	case errors.Is(err, storepkg.ErrProjectIDRetired):
		writeError(w, http.StatusConflict, "PROJECT_ID_RETIRED", err.Error())
	case errors.Is(err, storepkg.ErrProjectIDTaken):
		writeError(w, http.StatusConflict, "PROJECT_ID_TAKEN", err.Error())
	default:
		accountsUnavailable(w, what, err)
	}
}

func (a *accounts) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.store.ListUsers(r.Context())
	if err != nil {
		accountsUnavailable(w, "list users", err)
		return
	}
	writeData(w, http.StatusOK, users)
}

func (a *accounts) createUser(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID          string   `json:"id"`
		DisplayName string   `json:"displayName"`
		Role        string   `json:"role"`
		ProjectIDs  []string `json:"projectIds"`
	}
	if !readAccountBody(w, r, &request) {
		return
	}
	if err := domain.CheckUserID(request.ID); err != nil {
		invalidUser(w, err.Error())
		return
	}
	if !cleanName(&request.DisplayName) {
		invalidUser(w, nameRule)
		return
	}
	switch request.Role {
	case domain.RoleUser:
	case domain.RoleAdmin:
		request.ProjectIDs = nil // admins use every project
	default:
		invalidUser(w, roleRule)
		return
	}
	if !a.startHashing(w, r) {
		return
	}
	defer a.doneHashing()
	password := temporaryPassword()
	hash, err := a.hash(password)
	if err != nil {
		accountsUnavailable(w, "hash password", err)
		return
	}
	if request.ProjectIDs == nil {
		request.ProjectIDs = []string{}
	}
	user, err := a.store.CreateUser(r.Context(), domain.User{ID: request.ID, DisplayName: request.DisplayName, Role: request.Role}, hash, request.ProjectIDs)
	if err != nil {
		writeAccountError(w, "create user", err, "project")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"user": user, "temporaryPassword": password}})
}

func (a *accounts) updateUser(w http.ResponseWriter, r *http.Request) {
	var update domain.UserUpdate
	if !readAccountBody(w, r, &update) {
		return
	}
	if update.DisplayName != nil && !cleanName(update.DisplayName) {
		invalidUser(w, nameRule)
		return
	}
	if update.Role != nil && *update.Role != domain.RoleAdmin && *update.Role != domain.RoleUser {
		invalidUser(w, roleRule)
		return
	}
	user, err := a.store.UpdateUser(r.Context(), chi.URLParam(r, "userID"), update)
	if err != nil {
		writeAccountError(w, "update user", err, "user")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": user})
}

func (a *accounts) deleteUser(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteUser(r.Context(), chi.URLParam(r, "userID")); err != nil {
		writeAccountError(w, "delete user", err, "user")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *accounts) resetPassword(w http.ResponseWriter, r *http.Request) {
	if !a.startHashing(w, r) {
		return
	}
	defer a.doneHashing()
	password := temporaryPassword()
	hash, err := a.hash(password)
	if err == nil {
		err = a.store.ResetPassword(r.Context(), chi.URLParam(r, "userID"), hash)
	}
	if err != nil {
		writeAccountError(w, "reset password", err, "user")
		return
	}
	// Somebody who locked themselves out by guessing gets in with the new one at once.
	a.lock.succeeded(chi.URLParam(r, "userID"))
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]string{"temporaryPassword": password}})
}

func (a *accounts) listProjectSummaries(w http.ResponseWriter, r *http.Request) {
	projects, err := a.store.ListProjectSummaries(r.Context())
	if err != nil {
		accountsUnavailable(w, "list projects", err)
		return
	}
	writeData(w, http.StatusOK, projects)
}

func (a *accounts) getProject(w http.ResponseWriter, r *http.Request) {
	project, err := a.store.GetProjectSummary(r.Context(), chi.URLParam(r, "projectID"))
	if err != nil {
		writeAccountError(w, "read project", err, "project")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": project})
}

func (a *accounts) createProject(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !readAccountBody(w, r, &request) {
		return
	}
	if err := domain.CheckProjectID(request.ID); err != nil {
		invalidProject(w, err.Error())
		return
	}
	if !cleanName(&request.Name) {
		invalidProject(w, nameRule)
		return
	}
	if !cleanDescription(&request.Description) {
		invalidProject(w, descriptionRule)
		return
	}
	project, err := a.store.CreateProject(r.Context(), request.ID, request.Name, request.Description)
	if err != nil {
		writeAccountError(w, "create project", err, "project")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"data": project})
}

func (a *accounts) updateProject(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if !readAccountBody(w, r, &request) {
		return
	}
	if request.Name != nil && !cleanName(request.Name) {
		invalidProject(w, nameRule)
		return
	}
	if request.Description != nil && !cleanDescription(request.Description) {
		invalidProject(w, descriptionRule)
		return
	}
	project, err := a.store.UpdateProject(r.Context(), chi.URLParam(r, "projectID"), request.Name, request.Description)
	if err != nil {
		writeAccountError(w, "update project", err, "project")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": project})
}

func projectBusy(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "PROJECT_BUSY", "the project is being changed; try again shortly")
}

// deleteProject refuses while the project has anything in it, here or in the cluster, and says what.
func (a *accounts) deleteProject(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	done, ok := a.changes.beginDelete(projectID)
	if !ok {
		projectBusy(w)
		return
	}
	defer done()
	var leftovers []string
	var unknown error
	contents, err := a.store.DeleteProject(r.Context(), projectID, func() error {
		if a.options.ProjectLeftovers == nil {
			return nil
		}
		if leftovers, unknown = a.options.ProjectLeftovers(r.Context(), projectID); unknown != nil {
			return unknown
		}
		if len(leftovers) > 0 {
			return errProjectLeftovers
		}
		return nil
	})
	if unknown != nil {
		log.Printf("delete project %s: look for leftovers: %v", projectID, unknown)
		writeError(w, http.StatusServiceUnavailable, "PROJECT_STATE_UNKNOWN", "could not tell whether the cluster still has something of the project; try again")
		return
	}
	if errors.Is(err, errProjectLeftovers) {
		log.Printf("delete project %s: the cluster still has %s", projectID, strings.Join(leftovers, ", "))
		writeError(w, http.StatusConflict, "PROJECT_HAS_LEFTOVERS", "the cluster still has "+strings.Join(leftovers, ", "))
		return
	}
	if errors.Is(err, storepkg.ErrProjectInUse) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{
			"code": "PROJECT_NOT_EMPTY", "message": "delete what is in the project first", "contents": contents,
		}})
		return
	}
	if err != nil {
		writeAccountError(w, "delete project", err, "project")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// projectFound answers and returns false when the project in the path does not exist.
func (a *accounts) projectFound(w http.ResponseWriter, r *http.Request) bool {
	if _, err := a.store.GetProjectSummary(r.Context(), chi.URLParam(r, "projectID")); err != nil {
		writeAccountError(w, "read project", err, "project")
		return false
	}
	return true
}

func (a *accounts) listMembers(w http.ResponseWriter, r *http.Request) {
	if !a.projectFound(w, r) {
		return
	}
	members, err := a.store.ListProjectMembers(r.Context(), chi.URLParam(r, "projectID"))
	if err != nil {
		accountsUnavailable(w, "list members", err)
		return
	}
	writeData(w, http.StatusOK, members)
}

func (a *accounts) addMembers(w http.ResponseWriter, r *http.Request) {
	var request struct {
		UserIDs []string `json:"userIds"`
	}
	if !readAccountBody(w, r, &request) || !a.projectFound(w, r) {
		return
	}
	if len(request.UserIDs) == 0 {
		invalidUser(w, "userIds must name at least one user")
		return
	}
	if err := a.store.AddProjectMembers(r.Context(), chi.URLParam(r, "projectID"), request.UserIDs); err != nil {
		writeAccountError(w, "add members", err, "user")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *accounts) removeMember(w http.ResponseWriter, r *http.Request) {
	if !a.projectFound(w, r) {
		return
	}
	if err := a.store.RemoveProjectMember(r.Context(), chi.URLParam(r, "projectID"), chi.URLParam(r, "userID")); err != nil {
		writeAccountError(w, "remove member", err, "user")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
