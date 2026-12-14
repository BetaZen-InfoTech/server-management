package services

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/net/publicsuffix"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
)

// RegistryNSIssue is a nameserver whose address at the domain registry is not
// this server's. The registry hands that address out together with the
// delegation, and only the registrar of the nameserver's own domain can change
// it: no DNS record on this server or at Cloudflare has any effect on it.
type RegistryNSIssue struct {
	Nameserver  string   `json:"nameserver"`
	RegistryIPs []string `json:"registry_ips"`
	ServerIP    string   `json:"server_ip"`
	Registrable string   `json:"registrable"` // the domain to open at its registrar
	Domains     []string `json:"domains"`     // panel domains that depend on it
}

var registryNSCache struct {
	sync.Mutex
	at     time.Time
	issues []RegistryNSIssue
}

// CheckRegistryNameservers compares, for every nameserver the panel's domains
// are delegated to, the registry's address with this server's.
func CheckRegistryNameservers(ctx context.Context, db *mongo.Database, refresh bool) ([]RegistryNSIssue, error) {
	registryNSCache.Lock()
	defer registryNSCache.Unlock()
	if !refresh && time.Since(registryNSCache.at) < 15*time.Minute {
		return registryNSCache.issues, nil
	}
	serverIP, _ := PanelServerIPs(ctx, db)
	if serverIP == "" {
		return []RegistryNSIssue{}, nil
	}
	cur, err := db.Collection(database.ColDNSZones).Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	var zones []struct {
		Domain string `bson:"domain"`
	}
	if err := cur.All(ctx, &zones); err != nil {
		return nil, err
	}

	// Who is delegated where.
	users, addrs := map[string][]string{}, map[string][]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, z := range zones {
		domain := normalizeDomain(z.Domain)
		if reg, err := publicsuffix.EffectiveTLDPlusOne(domain); err != nil || reg != domain {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			// The registry shows a nameserver's address only next to a delegation
			// to it, never when asked for the nameserver itself.
			answer := askRegistry(ctx, domain)
			mu.Lock()
			defer mu.Unlock()
			for _, ns := range parseDig(answer, domain, "NS") {
				users[ns] = append(users[ns], domain)
				for _, ip := range parseDig(answer, ns, "A") {
					if !containsString(addrs[ns], ip) {
						addrs[ns] = append(addrs[ns], ip)
					}
				}
			}
		}()
	}
	wg.Wait()

	issues := []RegistryNSIssue{}
	for ns, domains := range users {
		registrable, err := publicsuffix.EffectiveTLDPlusOne(ns)
		if err != nil {
			continue
		}
		atRegistry := addrs[ns]
		if len(atRegistry) == 0 || containsString(atRegistry, serverIP) {
			continue
		}
		// A nameserver that really runs elsewhere (Cloudflare, a second DNS
		// server) is fine. It is wrong only when its own record says "here".
		cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		own, err := publicDNSResolver().LookupHost(cctx, ns)
		cancel()
		if err != nil || !containsString(own, serverIP) {
			continue
		}
		sort.Strings(domains)
		issues = append(issues, RegistryNSIssue{Nameserver: ns, RegistryIPs: atRegistry, ServerIP: serverIP,
			Registrable: registrable, Domains: domains})
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].Nameserver < issues[j].Nameserver })
	registryNSCache.at, registryNSCache.issues = time.Now(), issues
	return issues, nil
}

// RegistryNSIssues is CheckRegistryNameservers for this panel.
func (s *DNSService) RegistryNSIssues(ctx context.Context, refresh bool) ([]RegistryNSIssue, error) {
	return CheckRegistryNameservers(ctx, s.db, refresh)
}

// askRegistry asks a server of the parent zone (the registry) for the delegation
// of a registrable domain and returns the raw answer, "" when there was none.
func askRegistry(ctx context.Context, domain string) string {
	_, parent, _ := strings.Cut(domain, ".")
	res, err := agent.RunCommand(ctx, "dig", "+short", "+time=3", "+tries=2", "@1.1.1.1", "NS", parent+".")
	if err != nil {
		return ""
	}
	tried := 0
	for _, srv := range strings.Fields(res.Output) {
		if !strings.HasSuffix(srv, ".") || tried == 3 {
			continue
		}
		tried++
		out, err := agent.RunCommand(ctx, "dig", "+norec", "+time=3", "+tries=1", "@"+srv, "NS", domain+".")
		if err == nil && strings.Contains(out.Output, "status: NOERROR") {
			return out.Output
		}
	}
	return ""
}

// parseDig returns the sorted values of name's records of the type, from any
// section: the registry gives both delegation and address as referral data.
func parseDig(out, name, rtype string) []string {
	var vals []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || strings.HasPrefix(f[0], ";") || !strings.EqualFold(f[3], rtype) ||
			!strings.EqualFold(strings.TrimSuffix(f[0], "."), name) {
			continue
		}
		v := strings.ToLower(strings.TrimSuffix(f[4], "."))
		if !containsString(vals, v) {
			vals = append(vals, v)
		}
	}
	sort.Strings(vals)
	return vals
}

// RegistryNSMessage says in one sentence what is wrong and where to fix it.
func RegistryNSMessage(issues []RegistryNSIssue) string {
	if len(issues) == 0 {
		return ""
	}
	var names, domains []string
	for _, i := range issues {
		names = append(names, i.Nameserver)
		for _, d := range i.Domains {
			if !containsString(domains, d) {
				domains = append(domains, d)
			}
		}
	}
	i := issues[0]
	return "The domain registry still gives " + strings.Join(i.RegistryIPs, ", ") + " as the address of " +
		strings.Join(names, ", ") + ". Sites on " + strings.Join(domains, ", ") +
		" load only sometimes and their SSL cannot renew. At the registrar of " + i.Registrable +
		", under Personal / Child nameservers, change the IP to " + i.ServerIP + "."
}
