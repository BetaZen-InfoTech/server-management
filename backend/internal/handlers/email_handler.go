package handlers

import (
	"strings"

	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/response"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/validator"
	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type EmailHandler struct {
	service  *services.EmailService
	mailHost func() string
	dns      *services.DNSService
}

// SetDNSService wires the DNS service so the Email page can produce the
// "publish these DNS records wherever your DNS is managed" bundle (MailDNSSetup)
// — the answer to "my mailboxes are on the panel but the domain's DNS is
// elsewhere; what do I tell them to set up?". Wired in main.go.
func (h *EmailHandler) SetDNSService(d *services.DNSService) { h.dns = d }

// SetMailHostResolver wires the panel's configured shared mail hostname
// (mailHostFQDN, e.g. "mailmx.betazeninfotech.com") so the mailbox UI can show
// the ONE incoming/outgoing server every mailbox connects to — the host that
// actually carries the valid IMAP/POP3/SMTP certificate. Wired in main.go from
// ConfigService.GetMailHostname. Exposed to both WHM and the User Panel.
func (h *EmailHandler) SetMailHostResolver(fn func() string) { h.mailHost = fn }

// MailHostname returns the shared mail host the UI should display as the
// incoming/outgoing server for every mailbox. GET /{whm,cpanel}/email/mail-hostname.
func (h *EmailHandler) MailHostname(c *fiber.Ctx) error {
	host := "mailmx.betazeninfotech.com"
	if h.mailHost != nil {
		if v := h.mailHost(); v != "" {
			host = v
		}
	}
	return response.Success(c, fiber.Map{"mail_hostname": host})
}

// MailDNSSetup returns the DNS records to publish (wherever the domain's DNS is
// managed) plus the mail-client connection settings for a panel-hosted mail
// domain. GET /{whm,cpanel}/email/dns-setup/:domain. Read-only. Tenant-scoped:
// a vendor can only read their own domains (AssertOwnsDomain is a no-op for the
// owner / super-admin).
func (h *EmailHandler) MailDNSSetup(c *fiber.Ctx) error {
	if h.dns == nil {
		return response.InternalError(c, "DNS service not available")
	}
	domain := strings.ToLower(strings.TrimSpace(c.Params("domain")))
	if domain == "" {
		return response.BadRequest(c, "domain is required", nil)
	}
	// Ownership is enforced inside MailDNSSetup via the caller scope (a no-op for
	// the owner / super-admin, a tenant check for a vendor).
	setup, err := h.dns.MailDNSSetup(c.UserContext(), domain)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, setup)
}

func NewEmailHandler(s *services.EmailService) *EmailHandler {
	return &EmailHandler{service: s}
}

func (h *EmailHandler) ListMailboxes(c *fiber.Ctx) error {
	page := c.QueryInt("page", 1)
	limit := c.QueryInt("limit", 20)
	domain := c.Query("domain")
	mailboxes, total, err := h.service.ListMailboxes(c.UserContext(), domain, page, limit)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Paginated(c, mailboxes, page, limit, total)
}

func (h *EmailHandler) GetMailbox(c *fiber.Ctx) error {
	id := c.Params("id")
	m, err := h.service.GetMailbox(c.UserContext(), id)
	if err != nil {
		return response.NotFound(c, "Mailbox not found")
	}
	return response.Success(c, m)
}

func (h *EmailHandler) CreateMailbox(c *fiber.Ctx) error {
	var req models.CreateMailboxRequest
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	m, err := h.service.CreateMailbox(c.UserContext(), &req)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Created(c, m)
}

func (h *EmailHandler) UpdateMailbox(c *fiber.Ctx) error {
	id := c.Params("id")
	var body map[string]interface{}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	// Provenance is stamped from the session, never trusted from the body —
	// so `password_set_via:"panel"` truly means a panel operator did it
	// (v3.1.180). Strip any client-supplied values first.
	delete(body, "password_set_via")
	delete(body, "password_set_by")
	if _, changingPass := body["password"]; changingPass {
		body["password_set_via"] = "panel"
		if em, _ := c.Locals("email").(string); em != "" {
			body["password_set_by"] = em
		} else if uid, _ := c.Locals("user_id").(string); uid != "" {
			body["password_set_by"] = uid
		}
	}
	m, err := h.service.UpdateMailbox(c.UserContext(), id, body)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, m)
}

func (h *EmailHandler) DeleteMailbox(c *fiber.Ctx) error {
	id := c.Params("id")
	if err := h.service.DeleteMailbox(c.UserContext(), id); err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.SuccessMessage(c, "Mailbox deleted", nil)
}

func (h *EmailHandler) ListForwarders(c *fiber.Ctx) error {
	domain := c.Query("domain")
	fwds, err := h.service.ListForwarders(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fwds)
}

func (h *EmailHandler) CreateForwarder(c *fiber.Ctx) error {
	var req models.EmailForwarder
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	f, err := h.service.CreateForwarder(c.UserContext(), &req)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Created(c, f)
}

func (h *EmailHandler) UpdateForwarder(c *fiber.Ctx) error {
	id := c.Params("id")
	var req models.EmailForwarder
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	f, err := h.service.UpdateForwarder(c.UserContext(), id, req.Destinations, req.KeepCopy)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, f)
}

func (h *EmailHandler) DeleteForwarder(c *fiber.Ctx) error {
	id := c.Params("id")
	if err := h.service.DeleteForwarder(c.UserContext(), id); err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.SuccessMessage(c, "Forwarder deleted", nil)
}

func (h *EmailHandler) UpdateSpamSettings(c *fiber.Ctx) error {
	domain := c.Params("domain")
	var req models.SpamSettings
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	req.Domain = domain
	if err := h.service.UpdateSpamSettings(c.UserContext(), &req); err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.SuccessMessage(c, "Spam settings updated", nil)
}

func (h *EmailHandler) SetupDKIM(c *fiber.Ctx) error {
	domain := c.Params("domain")
	result, err := h.service.SetupDKIM(c.UserContext(), domain)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, result)
}

func (h *EmailHandler) WebmailToken(c *fiber.Ctx) error {
	var req struct {
		Email string `json:"email" validate:"required,email"`
	}
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(req); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	// Lowercase + trim before handing off so a panel user typing
	// "Admin@example.com" against a mailbox stored as "admin@example.com"
	// (or vice versa) still resolves. The service layer also folds case
	// internally, but doing it here keeps the request log + audit trail
	// reading the canonical form.
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	token, err := h.service.GenerateWebmailToken(c.UserContext(), req.Email)
	if err != nil {
		// "mailbox not found" should land as a 404 to the UI so the
		// toast reads "Mailbox not found" instead of "Internal error".
		if strings.HasPrefix(err.Error(), "mailbox not found") {
			return response.NotFound(c, err.Error())
		}
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, map[string]string{
		"token": token,
		"url":   "/webmail/sso.php?token=" + token,
	})
}

// SendTest sends a test message from a panel-managed mailbox through
// local Postfix submission with SMTP-AUTH. Returns 200 with the full
// SMTP exchange trace on success, 422 with the same trace on failure —
// whichever side the break is on (auth, relay, DNS), the trace is in
// the response body so the operator can diagnose without digging
// through /var/log/mail.log.
func (h *EmailHandler) SendTest(c *fiber.Ctx) error {
	id := c.Params("id")
	var body struct {
		To string `json:"to" validate:"required,email"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "Invalid request body", nil)
	}
	if errs := validator.Validate(body); errs != nil {
		return response.BadRequest(c, "Validation failed", errs)
	}
	trace, err := h.service.SendTest(c.UserContext(), id, body.To)
	if err != nil {
		return c.Status(fiber.StatusUnprocessableEntity).JSON(fiber.Map{
			"success": false,
			"error": fiber.Map{
				"code":    "SMTP_TEST_FAILED",
				"message": err.Error(),
				"details": fiber.Map{"trace": trace},
			},
		})
	}
	return response.Success(c, fiber.Map{"trace": trace})
}

// ReconcileConfig rewrites the Dovecot + Postfix wiring on the VPS to
// match what EmailService expects. One-shot fix for servers installed
// with an earlier fragile sed-based setup; harmless to run on a
// working server since every step is idempotent. Platform-owner only.
func (h *EmailHandler) ReconcileConfig(c *fiber.Ctx) error {
	log, err := h.service.ReconcileConfig(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fiber.Map{"log": log})
}

// ─────────────────────────────────────────────────────────────────────
// Bulk operations — Export / Upload / Delete (OTP-gated)
// ─────────────────────────────────────────────────────────────────────

// BulkUploadTemplate returns a sample CSV/XLSX an operator downloads,
// edits in Excel / Numbers, and re-uploads. Generated from code so
// adding a new column is one edit in email_bulk_service.go, not a
// stale asset on disk.
func (h *EmailHandler) BulkUploadTemplate(c *fiber.Ctx) error {
	format := strings.ToLower(strings.TrimSpace(c.Query("format", "csv")))
	// Cpanel surface omits the `user` column — vendors can't pick a
	// domain owner because the backend overrides it to the
	// authenticated caller. Including it would just confuse them.
	omitUser := strings.HasPrefix(c.Path(), "/api/v1/cpanel/")
	if format == "xlsx" || format == "excel" {
		buf, err := services.BulkMailboxUploadXLSXTemplate(omitUser)
		if err != nil {
			return response.InternalError(c, "build xlsx template: "+err.Error())
		}
		c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatXLSX))
		c.Set("Content-Disposition", `attachment; filename="`+services.BulkMailboxUploadXLSXTemplateName()+`"`)
		return c.Send(buf)
	}
	c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatCSV))
	c.Set("Content-Disposition", `attachment; filename="`+services.BulkMailboxUploadCSVTemplateName()+`"`)
	return c.Send(services.BulkMailboxUploadCSVTemplate(omitUser))
}

// BulkUpload (POST /email/bulk-upload) accepts a CSV/XLSX file with
// one row per mailbox. Blank password column → server-generates a
// secure password, returned in the response. Per-row failures don't
// abort the loop; the operator gets a result table.
//
// Multipart form field: file (required, .csv or .xlsx).
func (h *EmailHandler) BulkUpload(c *fiber.Ctx) error {
	fh, err := c.FormFile("file")
	if err != nil {
		// Hint at the most common mistake: the request was JSON-bodied,
		// or the multipart field was named something other than `file`.
		// curl: `-F file=@path.xlsx`. Postman: Body → form-data, key
		// `file`, type File. axios: pass FormData WITHOUT a manual
		// `Content-Type` header (the browser sets it together with
		// the boundary; setting it bare strips the boundary).
		return response.BadRequest(c,
			"file is required — POST as multipart/form-data with a field named 'file' (curl: -F file=@path.xlsx; Postman: Body → form-data, key 'file', type File). Sending JSON body or omitting the boundary in Content-Type both surface this error.",
			nil,
		)
	}
	if fh.Size > 10*1024*1024 {
		return response.BadRequest(c, "file too large (max 10 MB)", nil)
	}
	f, err := fh.Open()
	if err != nil {
		return response.BadRequest(c, "could not open uploaded file: "+err.Error(), nil)
	}
	defer f.Close()
	resp, err := h.service.BulkUploadMailboxesFromContentType(
		c.UserContext(), f, fh.Header.Get("Content-Type"), fh.Filename,
	)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, resp)
}

// Export (GET /email/export?format=csv|xlsx&ids=<csv>&all=true&token=<otp-token>)
// returns the selected mailboxes (or all visible ones when all=true)
// as a CSV / XLSX download.
//
// The `token` query param is the OTP confirmation token from
// /email/bulk-export/confirm. When present + valid, the export
// includes the `password` column with AES-decrypted plaintexts.
// Without the token, the export still works but the password column
// is omitted — operator gets the directory data without the secrets.
func (h *EmailHandler) Export(c *fiber.Ctx) error {
	format := strings.ToLower(strings.TrimSpace(c.Query("format", "csv")))
	all := strings.EqualFold(c.Query("all"), "true") || c.Query("all") == "1"
	idsParam := strings.TrimSpace(c.Query("ids", ""))
	var ids []string
	if idsParam != "" {
		for _, raw := range strings.Split(idsParam, ",") {
			id := strings.TrimSpace(raw)
			if id != "" {
				ids = append(ids, id)
			}
		}
	}

	// Password reveal gate — only honored when the OTP query param
	// resolves to a valid, unexpired, kind=export confirmation tied
	// to the calling user. Failure modes (bad token, wrong code
	// already, expired, attempt cap hit) return a 400 with the
	// service-supplied reason so the UI can surface it; the operator
	// never gets a silently-stripped password column without
	// feedback.
	includePassword := false
	if rawTok := strings.TrimSpace(c.Query("token")); rawTok != "" {
		uidStr, _ := c.Locals("user_id").(string)
		uid, err := primitive.ObjectIDFromHex(uidStr)
		if err != nil {
			return response.Unauthorized(c, "missing user context")
		}
		code := strings.TrimSpace(c.Query("code"))
		if code == "" {
			return response.BadRequest(c, "code is required when token is supplied", nil)
		}
		confirmedIDs, cerr := h.service.ConfirmBulkMailboxExport(c.UserContext(), uid, rawTok, code)
		if cerr != nil {
			return response.BadRequest(c, cerr.Error(), nil)
		}
		ids = confirmedIDs
		all = false
		includePassword = true
	}

	rows, err := h.service.FetchMailboxesForExport(c.UserContext(), ids, all, includePassword)
	if err != nil {
		return response.InternalError(c, err.Error())
	}

	if format == "xlsx" || format == "excel" {
		buf, xerr := services.ExportMailboxesXLSX(rows, includePassword)
		if xerr != nil {
			return response.InternalError(c, "build xlsx: "+xerr.Error())
		}
		c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatXLSX))
		c.Set("Content-Disposition", `attachment; filename="`+services.MailboxExportFilenameXLSX()+`"`)
		return c.Send(buf)
	}
	c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatCSV))
	c.Set("Content-Disposition", `attachment; filename="`+services.MailboxExportFilenameCSV()+`"`)
	return c.Send(services.ExportMailboxesCSV(rows, includePassword))
}

// BulkDeleteRequestOTP is step 1 of the OTP-gated bulk-delete flow.
// Body: { "ids": ["<hex>", ...] }
// Returns: token + email + preview list.
func (h *EmailHandler) BulkDeleteRequestOTP(c *fiber.Ctx) error {
	uidStr, _ := c.Locals("user_id").(string)
	uid, err := primitive.ObjectIDFromHex(uidStr)
	if err != nil {
		return response.Unauthorized(c, "missing user context")
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	res, err := h.service.RequestBulkMailboxDeleteOTP(c.UserContext(), uid, body.IDs)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, res)
}

// BulkDeleteConfirm is step 2: verify code + run DeleteMailbox per
// id. Body: { "token": "...", "code": "123456" }.
func (h *EmailHandler) BulkDeleteConfirm(c *fiber.Ctx) error {
	uidStr, _ := c.Locals("user_id").(string)
	uid, err := primitive.ObjectIDFromHex(uidStr)
	if err != nil {
		return response.Unauthorized(c, "missing user context")
	}
	var body struct {
		Token string `json:"token"`
		Code  string `json:"code"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	if strings.TrimSpace(body.Token) == "" || strings.TrimSpace(body.Code) == "" {
		return response.BadRequest(c, "token and code are required", nil)
	}
	res, err := h.service.ConfirmBulkMailboxDelete(c.UserContext(), uid, body.Token, body.Code)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, res)
}

// BulkExportRequestOTP is step 1 of the password-reveal flow. Body
// shape mirrors BulkDeleteRequestOTP — same selection list, same
// outcome shape. Step 2 is implicit: the Export endpoint accepts
// the resulting token + code as query params.
func (h *EmailHandler) BulkExportRequestOTP(c *fiber.Ctx) error {
	uidStr, _ := c.Locals("user_id").(string)
	uid, err := primitive.ObjectIDFromHex(uidStr)
	if err != nil {
		return response.Unauthorized(c, "missing user context")
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	res, err := h.service.RequestBulkMailboxExportOTP(c.UserContext(), uid, body.IDs)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, res)
}

// ─────────────────────────────────────────────────────────────────────
// Forwarder bulk operations — Template / Upload / Export / Delete (OTP)
// ─────────────────────────────────────────────────────────────────────
//
// Mirrors the mailbox bulk surface for forwarders. Lives here (same
// EmailHandler) so the existing cpanel/whm route registration only
// needs five new lines per surface and the service injection is
// already in place.
//
// Surface differences (whm vs cpanel) are detected via c.Path() so a
// single handler serves both — same pattern the mailbox bulk uses.

func (h *EmailHandler) BulkForwarderUploadTemplate(c *fiber.Ctx) error {
	format := strings.ToLower(strings.TrimSpace(c.Query("format", "csv")))
	omitUser := strings.HasPrefix(c.Path(), "/api/v1/cpanel/")
	if format == "xlsx" || format == "excel" {
		buf, err := services.BulkForwarderUploadXLSXTemplate(omitUser)
		if err != nil {
			return response.InternalError(c, "build xlsx template: "+err.Error())
		}
		c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatXLSX))
		c.Set("Content-Disposition", `attachment; filename="`+services.BulkForwarderUploadXLSXTemplateName()+`"`)
		return c.Send(buf)
	}
	c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatCSV))
	c.Set("Content-Disposition", `attachment; filename="`+services.BulkForwarderUploadCSVTemplateName()+`"`)
	return c.Send(services.BulkForwarderUploadCSVTemplate(omitUser))
}

func (h *EmailHandler) BulkForwarderUpload(c *fiber.Ctx) error {
	fh, err := c.FormFile("file")
	if err != nil {
		// Hint at the most common mistake: the request was JSON-bodied,
		// or the multipart field was named something other than `file`.
		// curl: `-F file=@path.xlsx`. Postman: Body → form-data, key
		// `file`, type File. axios: pass FormData WITHOUT a manual
		// `Content-Type` header (the browser sets it together with
		// the boundary; setting it bare strips the boundary).
		return response.BadRequest(c,
			"file is required — POST as multipart/form-data with a field named 'file' (curl: -F file=@path.xlsx; Postman: Body → form-data, key 'file', type File). Sending JSON body or omitting the boundary in Content-Type both surface this error.",
			nil,
		)
	}
	if fh.Size > 10*1024*1024 {
		return response.BadRequest(c, "file too large (max 10 MB)", nil)
	}
	f, err := fh.Open()
	if err != nil {
		return response.BadRequest(c, "could not open uploaded file: "+err.Error(), nil)
	}
	defer f.Close()
	resp, err := h.service.BulkUploadForwardersFromContentType(
		c.UserContext(), f, fh.Header.Get("Content-Type"), fh.Filename,
	)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, resp)
}

// ForwarderExport returns the selected forwarders (or all visible) as
// CSV / XLSX. NO OTP gate — destinations are visible in the same
// panel page already, the bulk download is convenience, not an
// escalation surface (the mailbox export gates because it can include
// AES-decrypted PASSWORDS; forwarders have no analogous secret).
func (h *EmailHandler) ForwarderExport(c *fiber.Ctx) error {
	format := strings.ToLower(strings.TrimSpace(c.Query("format", "csv")))
	all := strings.EqualFold(c.Query("all"), "true") || c.Query("all") == "1"
	idsParam := strings.TrimSpace(c.Query("ids", ""))
	var ids []string
	if idsParam != "" {
		for _, raw := range strings.Split(idsParam, ",") {
			id := strings.TrimSpace(raw)
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	rows, err := h.service.FetchForwardersForExport(c.UserContext(), ids, all)
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	if format == "xlsx" || format == "excel" {
		buf, xerr := services.ExportForwardersXLSX(rows)
		if xerr != nil {
			return response.InternalError(c, "build xlsx: "+xerr.Error())
		}
		c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatXLSX))
		c.Set("Content-Disposition", `attachment; filename="`+services.ForwarderExportFilenameXLSX()+`"`)
		return c.Send(buf)
	}
	c.Set("Content-Type", services.MimeForFormat(services.BulkUploadFormatCSV))
	c.Set("Content-Disposition", `attachment; filename="`+services.ForwarderExportFilenameCSV()+`"`)
	return c.Send(services.ExportForwardersCSV(rows))
}

func (h *EmailHandler) BulkForwarderDeleteRequestOTP(c *fiber.Ctx) error {
	uidStr, _ := c.Locals("user_id").(string)
	uid, err := primitive.ObjectIDFromHex(uidStr)
	if err != nil {
		return response.Unauthorized(c, "missing user context")
	}
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	res, err := h.service.RequestBulkForwarderDeleteOTP(c.UserContext(), uid, body.IDs)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, res)
}

func (h *EmailHandler) BulkForwarderDeleteConfirm(c *fiber.Ctx) error {
	uidStr, _ := c.Locals("user_id").(string)
	uid, err := primitive.ObjectIDFromHex(uidStr)
	if err != nil {
		return response.Unauthorized(c, "missing user context")
	}
	var body struct {
		Token string `json:"token"`
		Code  string `json:"code"`
	}
	if err := c.BodyParser(&body); err != nil {
		return response.BadRequest(c, "invalid request body", nil)
	}
	if strings.TrimSpace(body.Token) == "" || strings.TrimSpace(body.Code) == "" {
		return response.BadRequest(c, "token and code are required", nil)
	}
	res, err := h.service.ConfirmBulkForwarderDelete(c.UserContext(), uid, body.Token, body.Code)
	if err != nil {
		return response.BadRequest(c, err.Error(), nil)
	}
	return response.Success(c, res)
}

// RehydrateForwarderMaps rewrites /etc/postfix/virtual_alias_maps from
// every forwarder row in Mongo + runs postmap + reloads Postfix once.
// The same code path the server-transfer recovery step calls; exposed
// as a WHM admin endpoint so an operator who notices forward routing
// has drifted (after a server restore, a manual edit, etc.) can
// reconcile in one click.
func (h *EmailHandler) RehydrateForwarderMaps(c *fiber.Ctx) error {
	count, err := h.service.RebuildVirtualAliasMaps(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fiber.Map{
		"rebuilt":         true,
		"forwarder_count": count,
	})
}

// RehydrateMailboxMaps rewrites /etc/dovecot/users +
// /etc/postfix/virtual_mailbox_maps + /etc/postfix/virtual_mailbox_domains
// from every mailbox row in Mongo + runs postmap + reloads Dovecot +
// Postfix once. The same code path the server-transfer recovery step
// calls (post-3.1.47); exposed as a WHM admin endpoint so an operator
// who notices "transferred mailboxes appear in panel but inbound
// mail bounces 'user unknown'" can reconcile in one click.
//
// Common scenarios that need this:
//   - Server-transfer panel-records-only re-run (Mongo synced, files
//     not touched).
//   - Manual edit of /etc/dovecot/users that left it stale relative
//     to the panel.
//   - Filesystem restore from a Mongo-only backup.
func (h *EmailHandler) RehydrateMailboxMaps(c *fiber.Ctx) error {
	count, err := h.service.RebuildMailboxMaps(c.UserContext())
	if err != nil {
		return response.InternalError(c, err.Error())
	}
	return response.Success(c, fiber.Map{
		"rebuilt":        true,
		"mailbox_count":  count,
	})
}
