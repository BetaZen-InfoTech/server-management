package models

// MailDNSRecord is one DNS record an operator must publish — at WHOEVER is
// authoritative for the domain (the panel's PowerDNS, Cloudflare, the
// registrar, another host) — for panel-hosted mail to actually work. It is the
// answer to "my mailboxes live on the panel but the domain's DNS is elsewhere —
// what do I tell them to add?".
type MailDNSRecord struct {
	Purpose  string `json:"purpose"`            // "MX" | "SPF" | "DKIM" | "DMARC" | "Mail host"
	Type     string `json:"type"`               // MX | TXT | A
	Host     string `json:"host"`               // relative label: "@", "mail._domainkey", "_dmarc", …
	Name     string `json:"name"`               // full FQDN form, for providers that want the whole name
	Value    string `json:"value"`              // the record data (empty only for a DKIM key not generated yet)
	Priority *int   `json:"priority,omitempty"` // MX only
	TTL      int    `json:"ttl"`
	Required bool   `json:"required"` // false = informational (e.g. the shared mail host's own A record)
	Note     string `json:"note,omitempty"`
}

// MailClientSettings is what to type into a mail client or app — the Betazen
// Mail Flutter app, Outlook, Thunderbird, a phone — to connect to a mailbox the
// panel hosts. Every domain's mail is served by the one shared mail host (the
// host that carries the valid IMAP/POP3/SMTP certificate), so these values are
// the same for every mailbox; only the username (the full address) differs.
type MailClientSettings struct {
	IncomingHost string `json:"incoming_host"`
	IMAPPort     int    `json:"imap_port"`
	IMAPSecurity string `json:"imap_security"`
	POP3Port     int    `json:"pop3_port"`
	POP3Security string `json:"pop3_security"`
	OutgoingHost string `json:"outgoing_host"`
	SMTPPort     int    `json:"smtp_port"`
	SMTPSecurity string `json:"smtp_security"`
	Username     string `json:"username"` // example: the full email address (you@<domain>)
	AuthRequired bool   `json:"auth_required"`
}

// MailDNSSetup is the full "what DNS do I publish + how do I connect" bundle for
// a panel-hosted mail domain whose DNS may be managed somewhere else entirely.
type MailDNSSetup struct {
	Domain         string             `json:"domain"`
	MailHost       string             `json:"mail_host"`
	DNSManagedHere bool               `json:"dns_managed_here"` // a PowerDNS zone for this domain (or its parent) lives on the panel
	Delegated      bool               `json:"delegated"`        // the domain's LIVE nameservers actually point at the panel
	MailEnabled    bool               `json:"mail_enabled"`     // the domain's persisted Mail flag
	Records        []MailDNSRecord    `json:"records"`
	ClientSettings MailClientSettings `json:"client_settings"`
	Summary        string             `json:"summary"`
}
