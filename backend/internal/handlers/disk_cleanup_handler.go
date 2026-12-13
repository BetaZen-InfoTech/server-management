package handlers

import (
	"errors"
	"strings"

	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/response"
	"github.com/gofiber/fiber/v2"
)

// DiskCleanupHandler exposes the owner-only Disk Cleanup page: a read-only
// scan, an explicit "clean these categories" action, a per-file delete for
// stray large files, and a "what is using the disk" breakdown.
type DiskCleanupHandler struct{ service *services.DiskCleanupService }

func NewDiskCleanupHandler(s *services.DiskCleanupService) *DiskCleanupHandler {
	return &DiskCleanupHandler{service: s}
}

func (h *DiskCleanupHandler) Scan(c *fiber.Ctx) error {
	rep, err := h.service.Scan(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, rep)
}

// Clean deletes the selected categories. The body names categories only — the
// service re-scans and decides which paths that means.
func (h *DiskCleanupHandler) Clean(c *fiber.Ctx) error {
	var req struct {
		Categories []string `json:"categories"`
	}
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	run, err := h.service.Clean(c.UserContext(), req.Categories)
	if err != nil {
		if errors.Is(err, services.ErrCleanupBusy) {
			return response.Conflict(c, err.Error())
		}
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, run)
}

func (h *DiskCleanupHandler) DeleteFile(c *fiber.Ctx) error {
	var req struct {
		Path string `json:"path"`
	}
	if err := c.BodyParser(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		return response.BadRequest(c, "path is required", nil)
	}
	run, err := h.service.DeleteLargeFile(c.UserContext(), req.Path)
	if err != nil {
		if errors.Is(err, services.ErrCleanupBusy) {
			return response.Conflict(c, err.Error())
		}
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, run)
}

func (h *DiskCleanupHandler) Usage(c *fiber.Ctx) error {
	rep, err := h.service.Usage(c.UserContext(), c.Query("refresh") == "1")
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, rep)
}
