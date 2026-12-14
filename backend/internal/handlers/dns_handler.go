package handlers

import (
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/response"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/validator"
	"github.com/gofiber/fiber/v2"
)

type DNSHandler struct {
	service *services.DNSService
	cf      *services.CloudflareService
}

func NewDNSHandler(s *services.DNSService) *DNSHandler {
	return &DNSHandler{service: s}
}

// SetCloudflare wires the Cloudflare service (constructed elsewhere in main.go)
// so the DNS handler can serve the per-domain / per-record orange-cloud proxy
// overrides. Kept a setter so NewDNSHandler's signature stays one-arg.
func (h *DNSHandler) SetCloudflare(cf *services.CloudflareService) { h.cf = cf }

// RegistryCheck lists nameservers the domain registry still has an old address
// for. See services.CheckRegistryNameservers.
func (h *DNSHandler) RegistryCheck(c *fiber.Ctx) error {
	issues, err := h.service.RegistryNSIssues(c.UserContext(), c.Query("refresh") == "1")
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, issues)
}

// SetProxyModeZone sets the per-domain Cloudflare orange-cloud override
// (on/off/default) for a domain the caller owns, then reconciles the live zone.
// Tenant scoping mirrors the DNS record endpoints (AssertCallerOwnsDomain).
func (h *DNSHandler) SetProxyModeZone(c *fiber.Ctx) error {
	domain := c.Params("domain")
	if err := h.service.AssertCallerOwnsDomain(c.UserContext(), domain); err != nil {
		return response.Forbidden(c, "You do not have access to this domain")
	}
	if h.cf == nil {
		return response.InternalError(c, "cloudflare service unavailable")
	}
	var b struct {
		Mode string `json:"mode"`
	}
	if err := c.BodyParser(&b); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if err := h.cf.SetZoneProxyMode(c.UserContext(), domain, b.Mode); err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.SuccessMessage(c, "Domain proxy mode updated", nil)
}

// SetProxyModeRecord sets the per-record Cloudflare orange-cloud override
// (on/off/default) by the record's Mongo id (scoped to this domain's zone by the
// service). Tenant scoping via AssertCallerOwnsDomain.
func (h *DNSHandler) SetProxyModeRecord(c *fiber.Ctx) error {
	domain := c.Params("domain")
	if err := h.service.AssertCallerOwnsDomain(c.UserContext(), domain); err != nil {
		return response.Forbidden(c, "You do not have access to this domain")
	}
	if h.cf == nil {
		return response.InternalError(c, "cloudflare service unavailable")
	}
	var b struct {
		Mode string `json:"mode"`
	}
	if err := c.BodyParser(&b); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if err := h.cf.SetRecordProxyMode(c.UserContext(), domain, c.Params("id"), b.Mode); err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.SuccessMessage(c, "Record proxy mode updated", nil)
}

func (h *DNSHandler) ListZones(c *fiber.Ctx) error {
	zones, err := h.service.ListZones(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, zones)
}

func (h *DNSHandler) GetZone(c *fiber.Ctx) error {
	domain := c.Params("domain")
	zone, err := h.service.GetZone(c.UserContext(), domain)
	if err != nil {
		return response.NotFound(c, "Zone not found")
	}
	return response.Success(c, zone)
}

func (h *DNSHandler) CreateZone(c *fiber.Ctx) error {
	var req models.CreateZoneRequest
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	zone, err := h.service.CreateZone(c.UserContext(), &req)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Created(c, zone)
}

func (h *DNSHandler) DeleteZone(c *fiber.Ctx) error {
	domain := c.Params("domain")
	if err := h.service.DeleteZone(c.UserContext(), domain); err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.SuccessMessage(c, "Zone deleted", nil)
}

func (h *DNSHandler) ListRecords(c *fiber.Ctx) error {
	domain := c.Params("domain")
	records, err := h.service.ListRecords(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, records)
}

func (h *DNSHandler) AddRecord(c *fiber.Ctx) error {
	domain := c.Params("domain")
	var req models.CreateRecordRequest
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	record, err := h.service.AddRecord(c.UserContext(), domain, &req)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Created(c, record)
}

// BulkUpdateTTL handles POST /dns/bulk-ttl. The endpoint exists on
// both the WHM and cPanel route trees with the same handler — vendor
// scoping is enforced inside the service layer via CallerScope, not at
// the route level, so a tenant-scoped caller naturally sweeps only
// their own domains.
//
// Returns 200 even on partial failure — per-zone errors land in the
// `items[].error` field so the UI can show "succeeded on 4 of 5
// domains; example.org failed: …" without forcing the operator to
// retry the whole batch. A 4xx only fires on a malformed payload, an
// unsupported record type, or an out-of-range TTL.
func (h *DNSHandler) BulkUpdateTTL(c *fiber.Ctx) error {
	var req models.BulkTTLRequest
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	resp, err := h.service.BulkUpdateTTL(c.UserContext(), req.Types, req.TTL)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, resp)
}

// BulkAddRecords handles POST /dns/zones/:domain/records/bulk. Returns
// 200 even on partial failure — the per-item success/failure detail is
// in the body so the UI can render inline errors against the pending
// rows that produced them. A 4xx only fires on a malformed payload or
// validation failure of the WHOLE batch.
func (h *DNSHandler) BulkAddRecords(c *fiber.Ctx) error {
	domain := c.Params("domain")
	var req models.BulkRecordsRequest
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	resp, err := h.service.BulkAddRecords(c.UserContext(), domain, &req)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, resp)
}

func (h *DNSHandler) UpdateRecord(c *fiber.Ctx) error {
	domain := c.Params("domain")
	id := c.Params("id")
	var body map[string]interface{}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	record, err := h.service.UpdateRecord(c.UserContext(), domain, id, body)
	if err == nil {
		return response.Success(c, record)
	}
	// Fallback: a stale browser tab (loaded BEFORE heal-on-read backfilled
	// Mongo) sends the all-zeros ObjectID for any record that previously
	// only existed in PowerDNS. Resolve the row by current name+type and
	// retry — works for the common A/AAAA/CNAME case where the row still
	// exists under the original name.
	if name, ok := body["name"].(string); ok {
		rtype, _ := body["type"].(string)
		if name != "" && rtype != "" {
			if rec2, err2 := h.service.UpdateRecordByNameType(c.UserContext(), domain, name, rtype, body); err2 == nil {
				return response.Success(c, rec2)
			}
		}
	}
	return response.InternalError(c, err.Error())
}

func (h *DNSHandler) DeleteRecord(c *fiber.Ctx) error {
	domain := c.Params("domain")
	id := c.Params("id")

	if err := h.service.DeleteRecord(c.UserContext(), domain, id); err == nil {
		return response.SuccessMessage(c, "Record deleted", nil)
	} else if name := c.Query("name"); name != "" {
		// Stale-UI fallback: the row had no Mongo backing when the page
		// loaded, so the URL has the all-zeros ObjectID. Disambiguate
		// by the explicit ?name=&type=&value= the frontend can send.
		rtype := c.Query("type")
		val := c.Query("value")
		if rtype != "" {
			if err2 := h.service.DeleteRecordByNameType(c.UserContext(), domain, name, rtype, val); err2 != nil {
				return response.InternalError(c, err2.Error())
			}
			return response.SuccessMessage(c, "Record deleted", nil)
		}
		return response.InternalError(c, err.Error())
	} else {
		return response.InternalError(c, err.Error())
	}
}

// BulkDeleteRecords deletes several records from one zone in a single call
// (WHM "delete selected"). Each is removed + the rrset reconciled, so the zone
// stays consistent; a bad / already-gone id is reported in `failed`, not fatal.
func (h *DNSHandler) BulkDeleteRecords(c *fiber.Ctx) error {
	domain := c.Params("domain")
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if len(body.IDs) == 0 {
		return response.BadRequest(c, "No record ids provided", nil)
	}
	deleted, failed, err := h.service.DeleteRecordsBulk(c.UserContext(), domain, body.IDs)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fiber.Map{"deleted": deleted, "failed": failed})
}

func (h *DNSHandler) ExportZone(c *fiber.Ctx) error {
	domain := c.Params("domain")
	data, err := h.service.ExportZone(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	c.Set("Content-Type", "text/plain")
	return c.SendString(data)
}

// ReconcileZone heals Mongo↔PowerDNS drift for one zone — collapses
// duplicate rows in Mongo and rewrites every rrset via replace-rrset
// so PowerDNS matches the surviving Mongo state. The response carries
// counts (rrsets written, duplicates merged) so the WHM UI can show a
// confirmation toast.
func (h *DNSHandler) ReconcileZone(c *fiber.Ctx) error {
	domain := c.Params("domain")
	report, err := h.service.ReconcileZone(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, report)
}

// SwitchToPowerDNS performs the real Cloudflare→PowerDNS cutover for one domain:
// it makes the panel's own PowerDNS the authoritative provider in both the
// stored state and the effective routing, ensures the PowerDNS zone exists, and
// returns the live nameserver delegation status so the UI can tell the operator
// exactly which nameservers to set at the registrar. Owner-gated at the route.
func (h *DNSHandler) SwitchToPowerDNS(c *fiber.Ctx) error {
	domain := c.Params("domain")
	status, err := h.service.SwitchDomainToPowerDNS(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, status)
}

// ReconcileProviders corrects dns_zones.provider across every zone so it matches
// where each domain's registrar nameservers ACTUALLY point now — the
// migration-safe repair for "switching Cloudflare→PowerDNS did nothing" after a
// transfer or a registrar-side nameserver change. Conservative: unresolved or
// third-party nameservers are left untouched. Owner-gated at the route.
func (h *DNSHandler) ReconcileProviders(c *fiber.Ctx) error {
	report, err := h.service.ReconcileProvidersFromReality(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	// Also reconcile mail routing across every zone: repoint legacy per-domain MX
	// (mail.<domain>) onto the shared mail host AND normalize stale bootstrap SPF
	// (ip4:<old-panel-IP> → a:<mailhost>). This is the migration fix for "mail
	// stopped sending/receiving after the box changed IP" — the per-domain mail
	// records keep pointing at the dead IP, and on Cloudflare zones the IP sweep
	// deliberately skips mail records, so nothing else heals them. Runs in THIS
	// (CF-wired) server process, so Cloudflare zones propagate via the sync hook —
	// unlike the short-lived `bzpanel reconcile` CLI. Best-effort: a mail-reconcile
	// hiccup never fails the provider reconcile the UI is waiting on, and the mail
	// counts ride along so the "Reconcile all" button can report what it fixed.
	mailReport, mailErr := h.service.ReconcileMailMX(c.UserContext())
	out := fiber.Map{"providers": report}
	if mailErr == nil {
		out["mail"] = mailReport
	} else {
		out["mail_error"] = mailErr.Error()
	}
	return response.Success(c, out)
}
