package handlers

import (
	"errors"

	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/response"
	"github.com/gofiber/fiber/v2"
)

// LoopbackHosts returns the setting and the last check of the "local answers
// for self-hosted domains" list (the panel's block in /etc/hosts).
func (h *MaintenanceHandler) LoopbackHosts(c *fiber.Ctx) error {
	return response.Success(c, services.GetLoopbackHostsState())
}

// LoopbackHostsRun starts a check in the background. The page polls
// LoopbackHosts until "running" is false.
func (h *MaintenanceHandler) LoopbackHostsRun(c *fiber.Ctx) error {
	started := services.StartLoopbackHostsSync()
	return response.Success(c, fiber.Map{"started": started})
}

// LoopbackHostsSet turns the feature on or off. Off also removes the panel's
// lines from /etc/hosts; the chosen names are kept.
func (h *MaintenanceHandler) LoopbackHostsSet(c *fiber.Ctx) error {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.BodyParser(&req); err != nil || req.Enabled == nil {
		return response.BadRequest(c, "enabled (true or false) is required", nil)
	}
	if err := services.SetLoopbackHostsEnabled(*req.Enabled); err != nil {
		return response.InternalError(c, err.Error())
	}
	if *req.Enabled {
		services.StartLoopbackHostsSync()
	}
	return response.Success(c, services.GetLoopbackHostsState())
}

// LoopbackHostsNames turns single names on or off. A name is checked before it
// is turned on; "results" says for each one whether it is local now and, if
// not, why.
func (h *MaintenanceHandler) LoopbackHostsNames(c *fiber.Ctx) error {
	var req struct {
		Names []string `json:"names"`
		Local *bool    `json:"local"`
	}
	if err := c.BodyParser(&req); err != nil || req.Local == nil || len(req.Names) == 0 {
		return response.BadRequest(c, "names and local (true or false) are required", nil)
	}
	if len(req.Names) > 20 {
		return response.BadRequest(c, "at most 20 names at a time", nil)
	}
	results, err := services.SetLoopbackNames(c.UserContext(), req.Names, *req.Local)
	switch {
	case errors.Is(err, services.ErrLoopbackBusy):
		return response.Conflict(c, "A check is running. Try again when it has finished.")
	case errors.Is(err, services.ErrLoopbackOff):
		return response.Conflict(c, "Local answers are turned off. Turn them on first.")
	case errors.Is(err, services.ErrLoopbackBadName):
		return response.BadRequest(c, err.Error(), nil)
	case err != nil:
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fiber.Map{"results": results, "state": services.GetLoopbackHostsState()})
}
