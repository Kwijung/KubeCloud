package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vldskj/fjord-cloud/backend/internal/domain"
	storepkg "github.com/vldskj/fjord-cloud/backend/internal/store"
)

// registerMachineTypeRoutes adds machine type management under /api/v1/admin. Like the other admin routes they are
// unauthenticated until accounts and roles exist; then only the admin role may call them.
func registerMachineTypeRoutes(router chi.Router, store Store) {
	router.Get("/api/v1/admin/machine-types", func(w http.ResponseWriter, r *http.Request) {
		machineTypes, err := store.ListAllMachineTypes(r.Context())
		if err != nil {
			log.Printf("list machine types: %v", err)
			writeError(w, http.StatusInternalServerError, "MACHINE_TYPES_UNAVAILABLE", "failed to list machine types")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": machineTypes})
	})

	router.Post("/api/v1/admin/machine-types", func(w http.ResponseWriter, r *http.Request) {
		var input domain.MachineTypeInput
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
			return
		}
		if strings.TrimSpace(input.Name) == "" || input.CPU == 0 || input.MemoryBytes == 0 || input.RootDiskBytes == 0 {
			writeError(w, http.StatusBadRequest, "INVALID_MACHINE_TYPE_REQUEST", "name, cpu, memoryBytes and rootDiskBytes are required")
			return
		}
		machineType, err := store.CreateMachineType(r.Context(), input)
		if err != nil {
			writeMachineTypeError(w, "create machine type "+input.Name, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"data": machineType})
	})

	router.Patch("/api/v1/admin/machine-types/{machineTypeID}", func(w http.ResponseWriter, r *http.Request) {
		var update domain.MachineTypeUpdate
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
			return
		}
		machineType, err := store.UpdateMachineType(r.Context(), chi.URLParam(r, "machineTypeID"), update)
		if err != nil {
			writeMachineTypeError(w, "update machine type "+chi.URLParam(r, "machineTypeID"), err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": machineType})
	})

	router.Put("/api/v1/admin/machine-types/custom", func(w http.ResponseWriter, r *http.Request) {
		var settings domain.CustomMachineTypeSettings
		if err := json.NewDecoder(r.Body).Decode(&settings); err != nil {
			writeError(w, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
			return
		}
		updated, err := store.UpdateCustomMachineTypeSettings(r.Context(), settings)
		if err != nil {
			writeMachineTypeError(w, "update custom machine type settings", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": updated})
	})

	router.Delete("/api/v1/admin/machine-types/{machineTypeID}", func(w http.ResponseWriter, r *http.Request) {
		if err := store.DeleteMachineType(r.Context(), chi.URLParam(r, "machineTypeID")); err != nil {
			writeMachineTypeError(w, "delete machine type "+chi.URLParam(r, "machineTypeID"), err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeMachineTypeError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, storepkg.ErrMachineTypeNotFound):
		writeError(w, http.StatusNotFound, "MACHINE_TYPE_NOT_FOUND", "machine type was not found")
	case errors.Is(err, storepkg.ErrMachineTypeInvalid):
		writeError(w, http.StatusBadRequest, "MACHINE_TYPE_INVALID", err.Error())
	case errors.Is(err, storepkg.ErrMachineTypeNameTaken):
		writeError(w, http.StatusConflict, "MACHINE_TYPE_NAME_TAKEN", "a machine type with this name already exists")
	case errors.Is(err, storepkg.ErrMachineTypeInUse):
		writeError(w, http.StatusConflict, "MACHINE_TYPE_IN_USE", "virtual machines use this machine type; disable it instead of resizing or deleting it")
	default:
		log.Printf("%s: %v", action, err)
		writeError(w, http.StatusInternalServerError, "MACHINE_TYPE_UPDATE_FAILED", "failed to change the machine type")
	}
}
