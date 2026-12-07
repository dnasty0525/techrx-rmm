package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

func init() {
	Register(bitdefender{})
	Register(malwarebytes{})
	Register(acronis{})
	Register(veeam{})
	Register(backblazeB2{})
	Register(opnsense{})
	Register(webhook{key: "webhook_antivirus", name: "Generic AV / EDR webhook", category: "antivirus"})
	Register(webhook{key: "webhook_firewall", name: "Generic firewall / UTM webhook", category: "firewall"})
	Register(webhook{key: "webhook_backup", name: "Generic backup webhook", category: "backup"})
}

// ===================== Bitdefender GravityZone =====================
// JSON-RPC 2.0, Basic auth with the API key as username and empty password.

type bitdefender struct{}

func (bitdefender) Meta() Meta {
	return Meta{Key: "bitdefender", Name: "Bitdefender GravityZone", Category: "antivirus", Style: "api",
		Description: "Pulls managed endpoints with infection and update status. Needs an API key with the Network API enabled.",
		DocsURL:     "https://www.bitdefender.com/business/support/en/77209-125277-public-api.html",
		Fields: []Field{
			{Key: "api_url", Label: "Control Center API access URL", Required: true, Placeholder: "https://cloud.gravityzone.bitdefender.com/api",
				Help: "GravityZone > My Account > Control Center API"},
			{Key: "api_key", Label: "API key", Secret: true, Required: true},
			{Key: "parent_id", Label: "Company / group ID (optional)", Help: "Limit to one customer company in a partner console"},
		},
		Actions: []Action{{Key: "quick_scan", Label: "Run quick scan"}, {Key: "full_scan", Label: "Run full scan"}},
	}
}

func (b bitdefender) rpc(ctx context.Context, cfg map[string]string, method string, params any, out any) error {
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    any    `json:"data"`
		} `json:"error"`
	}
	body := map[string]any{"jsonrpc": "2.0", "id": fmt.Sprint(time.Now().UnixNano()), "method": method, "params": params}
	u := strings.TrimRight(cfg["api_url"], "/") + "/v1.0/jsonrpc/network"
	if err := doJSON(ctx, "POST", u, body, &resp, withBasic(cfg["api_key"], "")); err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("gravityzone %s: %s (%v)", method, resp.Error.Message, resp.Error.Data)
	}
	return json.Unmarshal(resp.Result, out)
}

func (b bitdefender) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	var assets []Asset
	for page := 1; page <= 50; page++ {
		params := map[string]any{"page": page, "perPage": 100, "isManaged": true}
		if cfg["parent_id"] != "" {
			params["parentId"] = cfg["parent_id"]
		}
		var res struct {
			Items      []map[string]any `json:"items"`
			PagesCount int              `json:"pagesCount"`
		}
		if err := b.rpc(ctx, cfg, "getEndpointsList", params, &res); err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			id := str(it, "id")
			a := Asset{ExternalID: id, Hostname: str(it, "name"), Name: str(it, "fqdn", "name"), Status: OK, Extra: map[string]string{}}
			var det map[string]any
			if err := b.rpc(ctx, cfg, "getManagedEndpointDetails", map[string]any{"endpointId": id}, &det); err == nil {
				var problems []string
				if inf, ok := boolean(det, "malwareStatus.infected"); ok && inf {
					a.Status = Critical
					problems = append(problems, "infected")
				}
				if det2, ok := boolean(det, "malwareStatus.detection"); ok && det2 && a.Status != Critical {
					a.Status = Warning
					problems = append(problems, "recent detection")
				}
				if out, ok := boolean(det, "agent.signatureOutdated"); ok && out {
					a.Status = worst(a.Status, Warning)
					problems = append(problems, "signatures outdated")
				}
				if out, ok := boolean(det, "agent.productOutdated"); ok && out {
					a.Status = worst(a.Status, Warning)
					problems = append(problems, "agent outdated")
				}
				a.LastSeen = parseTime(str(det, "lastSeen"))
				a.Extra["product_version"] = str(det, "agent.productVersion")
				if len(problems) == 0 {
					a.Detail = "protected"
				} else {
					a.Detail = strings.Join(problems, ", ")
				}
			} else {
				a.Status, a.Detail = Unknown, "details unavailable: "+truncate(err.Error(), 120)
			}
			assets = append(assets, a)
		}
		if page >= res.PagesCount {
			break
		}
	}
	return assets, nil
}

func (b bitdefender) RunAction(ctx context.Context, cfg map[string]string, action, externalID string) (string, error) {
	scanType := map[string]int{"quick_scan": 1, "full_scan": 2}[action]
	if scanType == 0 {
		return "", errors.New("unknown action")
	}
	var ok bool
	err := b.rpc(ctx, cfg, "createScanTask", map[string]any{"targetIds": []string{externalID}, "type": scanType}, &ok)
	if err != nil {
		return "", err
	}
	return "scan task created", nil
}

// ===================== Malwarebytes / ThreatDown Nebula =====================

type malwarebytes struct{}

func (malwarebytes) Meta() Meta {
	return Meta{Key: "malwarebytes", Name: "Malwarebytes / ThreatDown Nebula", Category: "antivirus", Style: "api",
		Description: "Pulls endpoints and flags ones that have stopped checking in. Create an OAuth2 client under Nebula > Integrate.",
		DocsURL:     "https://api.malwarebytes.com/nebula/v1/docs",
		Fields: []Field{
			{Key: "base_url", Label: "API base URL", Placeholder: "https://api.malwarebytes.com"},
			{Key: "account_id", Label: "Account ID", Required: true, Help: "The GUID after cloud.malwarebytes.com/ in your console URL"},
			{Key: "client_id", Label: "Client ID", Required: true},
			{Key: "client_secret", Label: "Client secret", Secret: true, Required: true},
			{Key: "stale_days", Label: "Warn if not seen for N days", Placeholder: "3"},
		},
		Actions: []Action{{Key: "scan", Label: "Threat scan"}},
	}
}

func mbBase(cfg map[string]string) string {
	if b := strings.TrimRight(cfg["base_url"], "/"); b != "" {
		return b
	}
	return "https://api.malwarebytes.com"
}

func (malwarebytes) token(ctx context.Context, cfg map[string]string) (string, error) {
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {"read write execute"}}.Encode()
	err := doJSON(ctx, "POST", mbBase(cfg)+"/oauth2/token", form, &tok, withBasic(cfg["client_id"], cfg["client_secret"]))
	if err == nil && tok.AccessToken == "" {
		err = errors.New("no access_token in response")
	}
	return tok.AccessToken, err
}

func (m malwarebytes) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	tok, err := m.token(ctx, cfg)
	if err != nil {
		return nil, err
	}
	stale := 3.0
	fmt.Sscan(cfg["stale_days"], &stale)
	var assets []Asset
	next := ""
	for i := 0; i < 50; i++ {
		u := mbBase(cfg) + "/nebula/v1/endpoints?page_size=200"
		if next != "" {
			u += "&next_cursor=" + url.QueryEscape(next)
		}
		var res struct {
			Endpoints  []map[string]any `json:"endpoints"`
			NextCursor string           `json:"next_cursor"`
		}
		if err := doJSON(ctx, "GET", u, nil, &res, withBearer(tok), withHeader("accountid", cfg["account_id"])); err != nil {
			return nil, err
		}
		for _, e := range res.Endpoints {
			host := str(e, "machine.host_name", "agent.host_name", "agent.fully_qualified_host_name", "host_name")
			a := Asset{ExternalID: str(e, "machine.id", "agent.machine_id", "id"), Hostname: host,
				Name: str(e, "agent.fully_qualified_host_name", "machine.host_name", "host_name"), Status: OK, Detail: "checking in"}
			last := parseTime(str(e, "agent.last_day_seen", "machine.last_day_seen", "last_day_seen"))
			a.LastSeen = last
			if last > 0 && time.Since(time.Unix(last, 0)).Hours() > stale*24 {
				a.Status, a.Detail = Warning, fmt.Sprintf("not seen for %.0f days", time.Since(time.Unix(last, 0)).Hours()/24)
			}
			if inf, ok := boolean(e, "machine.isolated"); ok && inf {
				a.Status, a.Detail = Critical, "endpoint is isolated"
			}
			assets = append(assets, a)
		}
		if res.NextCursor == "" {
			break
		}
		next = res.NextCursor
	}
	return assets, nil
}

func (m malwarebytes) RunAction(ctx context.Context, cfg map[string]string, action, externalID string) (string, error) {
	if action != "scan" {
		return "", errors.New("unknown action")
	}
	tok, err := m.token(ctx, cfg)
	if err != nil {
		return "", err
	}
	body := map[string]any{"command": "command.threat.scan", "machine_ids": []string{externalID}, "data": map[string]any{"scan_settings": map[string]any{"type": "ThreatScan", "remove": true}}}
	if err := doJSON(ctx, "POST", mbBase(cfg)+"/nebula/v1/jobs", body, nil, withBearer(tok), withHeader("accountid", cfg["account_id"])); err != nil {
		return "", err
	}
	return "scan job issued", nil
}

// ===================== Acronis Cyber Protect Cloud =====================

type acronis struct{}

func (acronis) Meta() Meta {
	return Meta{Key: "acronis", Name: "Acronis Cyber Protect Cloud", Category: "backup", Style: "api",
		Description: "Pulls active alerts (failed/missed backups, protection issues) and maps them to devices by resource name.",
		DocsURL:     "https://developer.acronis.com/doc/alerts/v1/reference/",
		Fields: []Field{
			{Key: "datacenter_url", Label: "Data center URL", Required: true, Placeholder: "https://us5-cloud.acronis.com"},
			{Key: "client_id", Label: "API client ID", Required: true, Help: "Management portal > Settings > API clients"},
			{Key: "client_secret", Label: "API client secret", Secret: true, Required: true},
		},
	}
}

func (acronis) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	base := strings.TrimRight(cfg["datacenter_url"], "/")
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := doJSON(ctx, "POST", base+"/api/2/idp/token", "grant_type=client_credentials", &tok, withBasic(cfg["client_id"], cfg["client_secret"])); err != nil {
		return nil, err
	}
	var res struct {
		Items []map[string]any `json:"items"`
	}
	if err := doJSON(ctx, "GET", base+"/api/alert_manager/v1/alerts?limit=1000", nil, &res, withBearer(tok.AccessToken)); err != nil {
		return nil, err
	}
	// one asset per resource, worst alert wins
	byRes := map[string]*Asset{}
	for _, al := range res.Items {
		resName := str(al, "details.resourceName", "details.machineName", "details.resource_name")
		if resName == "" {
			continue
		}
		sev := strings.ToLower(str(al, "severity"))
		st := Warning
		if sev == "critical" || sev == "error" {
			st = Critical
		} else if sev == "information" || sev == "info" {
			st = OK
		}
		a := byRes[resName]
		if a == nil {
			a = &Asset{ExternalID: str(al, "details.resourceId", "details.resourceName"), Hostname: resName, Name: resName, Status: OK}
			byRes[resName] = a
		}
		if worst(a.Status, st) != a.Status || a.Detail == "" {
			a.Detail = strings.TrimSpace(str(al, "type") + ": " + str(al, "details.planName", "details.errorMessage", "details.description"))
		}
		a.Status = worst(a.Status, st)
		if t := parseTime(str(al, "createdAt", "receivedAt")); t > a.LastSeen {
			a.LastSeen = t
		}
	}
	out := make([]Asset, 0, len(byRes))
	for _, a := range byRes {
		out = append(out, *a)
	}
	return out, nil
}

// ===================== Veeam Backup & Replication (REST) =====================

type veeam struct{}

func (veeam) Meta() Meta {
	return Meta{Key: "veeam", Name: "Veeam Backup & Replication", Category: "backup", Style: "api",
		Description: "Reads job states from the VBR REST API (v12+, port 9419). Job names are matched to devices when they contain the hostname.",
		DocsURL:     "https://helpcenter.veeam.com/docs/backup/vbr_rest/overview.html",
		Fields: []Field{
			{Key: "url", Label: "VBR REST URL", Required: true, Placeholder: "https://vbr.client.local:9419"},
			{Key: "username", Label: "Username", Required: true},
			{Key: "password", Label: "Password", Secret: true, Required: true},
			{Key: "api_version", Label: "x-api-version", Placeholder: "1.1-rev0"},
			{Key: "max_age_hours", Label: "Critical if no success in N hours", Placeholder: "36"},
		},
	}
}

func (veeam) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	base := strings.TrimRight(cfg["url"], "/")
	ver := cfg["api_version"]
	if ver == "" {
		ver = "1.1-rev0"
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	form := url.Values{"grant_type": {"password"}, "username": {cfg["username"]}, "password": {cfg["password"]}}.Encode()
	if err := doJSON(ctx, "POST", base+"/api/oauth2/token", form, &tok, withHeader("x-api-version", ver)); err != nil {
		return nil, err
	}
	var res struct {
		Data []map[string]any `json:"data"`
	}
	if err := doJSON(ctx, "GET", base+"/api/v1/jobs/states?limit=1000", nil, &res, withBearer(tok.AccessToken), withHeader("x-api-version", ver)); err != nil {
		return nil, err
	}
	maxAge := 36.0
	fmt.Sscan(cfg["max_age_hours"], &maxAge)
	var out []Asset
	for _, j := range res.Data {
		name := str(j, "name")
		last := parseTime(str(j, "lastRun"))
		result := str(j, "lastResult")
		a := Asset{ExternalID: str(j, "id"), Name: name, Hostname: name, LastSeen: last, Status: OK,
			Detail: fmt.Sprintf("last result %s", result), Extra: map[string]string{"type": str(j, "type"), "status": str(j, "status")}}
		switch strings.ToLower(result) {
		case "failed":
			a.Status = Critical
		case "warning":
			a.Status = Warning
		}
		if str(j, "status") != "Disabled" && last > 0 && time.Since(time.Unix(last, 0)).Hours() > maxAge {
			a.Status = Critical
			a.Detail = fmt.Sprintf("no run for %.0f hours (last result %s)", time.Since(time.Unix(last, 0)).Hours(), result)
		}
		out = append(out, a)
	}
	return out, nil
}

// ===================== Backblaze B2 (backup freshness) =====================

type backblazeB2 struct{}

func (backblazeB2) Meta() Meta {
	return Meta{Key: "backblaze_b2", Name: "Backblaze B2 (backup freshness)", Category: "backup", Style: "api",
		Description: "Checks that backups written to a B2 bucket (restic, Duplicati, Veeam, MSP360...) are recent. One prefix per device, e.g. hostname/.",
		DocsURL:     "https://www.backblaze.com/apidocs/introduction-to-the-b2-native-api",
		Fields: []Field{
			{Key: "key_id", Label: "Application key ID", Required: true},
			{Key: "app_key", Label: "Application key", Secret: true, Required: true},
			{Key: "bucket", Label: "Bucket name", Required: true},
			{Key: "prefixes", Label: "Device prefixes", Placeholder: "PC-01/, SERVER-02/", Help: "Comma separated. The prefix (minus slash) is matched to device hostnames. Empty = whole bucket."},
			{Key: "max_age_hours", Label: "Critical if newest file older than N hours", Placeholder: "36"},
		},
	}
}

func (backblazeB2) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	var auth struct {
		AccountID          string `json:"accountId"`
		AuthorizationToken string `json:"authorizationToken"`
		APIURL             string `json:"apiUrl"`
		APIInfo            struct {
			StorageAPI struct {
				APIURL string `json:"apiUrl"`
			} `json:"storageApi"`
		} `json:"apiInfo"`
	}
	if err := doJSON(ctx, "GET", "https://api.backblazeb2.com/b2api/v3/b2_authorize_account", nil, &auth, withBasic(cfg["key_id"], cfg["app_key"])); err != nil {
		return nil, err
	}
	api := auth.APIInfo.StorageAPI.APIURL
	if api == "" {
		api = auth.APIURL
	}
	var buckets struct {
		Buckets []struct {
			BucketID   string `json:"bucketId"`
			BucketName string `json:"bucketName"`
		} `json:"buckets"`
	}
	if err := doJSON(ctx, "POST", api+"/b2api/v3/b2_list_buckets", map[string]string{"accountId": auth.AccountID, "bucketName": cfg["bucket"]}, &buckets, withHeader("Authorization", auth.AuthorizationToken)); err != nil {
		return nil, err
	}
	if len(buckets.Buckets) == 0 {
		return nil, fmt.Errorf("bucket %q not found or key lacks access", cfg["bucket"])
	}
	bucketID := buckets.Buckets[0].BucketID
	maxAge := 36.0
	fmt.Sscan(cfg["max_age_hours"], &maxAge)
	prefixes := []string{""}
	if p := strings.TrimSpace(cfg["prefixes"]); p != "" {
		prefixes = nil
		for _, x := range strings.Split(p, ",") {
			if x = strings.TrimSpace(x); x != "" {
				prefixes = append(prefixes, x)
			}
		}
	}
	var out []Asset
	for _, prefix := range prefixes {
		newest := int64(0)
		files := 0
		start := ""
		for i := 0; i < 20; i++ { // up to 20k files scanned per prefix
			body := map[string]any{"bucketId": bucketID, "prefix": prefix, "maxFileCount": 1000}
			if start != "" {
				body["startFileName"] = start
			}
			var lf struct {
				Files []struct {
					FileName        string `json:"fileName"`
					UploadTimestamp int64  `json:"uploadTimestamp"`
				} `json:"files"`
				NextFileName *string `json:"nextFileName"`
			}
			if err := doJSON(ctx, "POST", api+"/b2api/v3/b2_list_file_names", body, &lf, withHeader("Authorization", auth.AuthorizationToken)); err != nil {
				return nil, err
			}
			for _, f := range lf.Files {
				files++
				if ts := f.UploadTimestamp / 1000; ts > newest {
					newest = ts
				}
			}
			if lf.NextFileName == nil {
				break
			}
			start = *lf.NextFileName
		}
		name := strings.TrimSuffix(prefix, "/")
		if name == "" {
			name = cfg["bucket"]
		}
		a := Asset{ExternalID: cfg["bucket"] + "/" + prefix, Hostname: name, Name: name, LastSeen: newest, Status: OK}
		switch {
		case files == 0:
			a.Status, a.Detail = Critical, "no backup files found"
		case time.Since(time.Unix(newest, 0)).Hours() > maxAge:
			a.Status, a.Detail = Critical, fmt.Sprintf("newest backup is %.0f hours old", time.Since(time.Unix(newest, 0)).Hours())
		default:
			a.Detail = fmt.Sprintf("%d files, newest %s", files, time.Unix(newest, 0).Format("2006-01-02 15:04"))
		}
		out = append(out, a)
	}
	return out, nil
}

// ===================== OPNsense firewall =====================

type opnsense struct{}

func (opnsense) Meta() Meta {
	return Meta{Key: "opnsense", Name: "OPNsense firewall", Category: "firewall", Style: "api",
		Description: "Checks appliance reachability and pending firmware updates via the OPNsense API (System > Access > Users > API keys).",
		DocsURL:     "https://docs.opnsense.org/development/api.html",
		Fields: []Field{
			{Key: "url", Label: "Firewall URL", Required: true, Placeholder: "https://fw.client.local"},
			{Key: "key", Label: "API key", Required: true},
			{Key: "secret", Label: "API secret", Secret: true, Required: true},
			{Key: "hostname", Label: "Device name to show", Placeholder: "client-fw01"},
		},
	}
}

func (opnsense) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	base := strings.TrimRight(cfg["url"], "/")
	name := cfg["hostname"]
	if name == "" {
		if u, err := url.Parse(base); err == nil {
			name = u.Hostname()
		}
	}
	a := Asset{ExternalID: base, Hostname: name, Name: name, Status: OK, LastSeen: time.Now().Unix(), Extra: map[string]string{}}
	var fw map[string]any
	if err := doJSON(ctx, "GET", base+"/api/core/firmware/status", nil, &fw, withBasic(cfg["key"], cfg["secret"])); err != nil {
		a.Status, a.Detail, a.LastSeen = Critical, "unreachable: "+truncate(err.Error(), 150), 0
		return []Asset{a}, nil
	}
	a.Extra["product_version"] = str(fw, "product_version", "product.product_version")
	switch strings.ToLower(str(fw, "status")) {
	case "update", "upgrade":
		a.Status, a.Detail = Warning, "firmware update available: "+str(fw, "status_msg")
	case "error":
		a.Status, a.Detail = Warning, "firmware check error: "+str(fw, "status_msg")
	default:
		a.Detail = "online, firmware " + a.Extra["product_version"]
	}
	return []Asset{a}, nil
}

// ===================== Generic inbound webhook =====================
// Accepts JSON objects or arrays like:
//   {"hostname":"PC-01","status":"critical","message":"Backup failed"}
// Common alternative keys are recognised (host, device, computer, severity,
// level, result, title, description, text).

type webhook struct {
	key, name, category string
}

func (w webhook) Meta() Meta {
	return Meta{Key: w.key, Name: w.name, Category: w.category, Style: "webhook",
		Description: "Point any product that can send an HTTP POST (FortiGate/SonicWall automation, backup job scripts, Zapier) at the webhook URL shown after saving.",
		Fields: []Field{
			{Key: "default_hostname", Label: "Default device name", Help: "Used when the payload has no hostname (e.g. a firewall reporting about itself)"},
		},
	}
}

func (webhook) Sync(ctx context.Context, cfg map[string]string) ([]Asset, error) {
	return nil, errors.New("webhook integrations are push-only")
}

func (w webhook) ParseWebhook(body []byte) ([]Asset, error) {
	var items []map[string]any
	if err := json.Unmarshal(body, &items); err != nil {
		var one map[string]any
		if err := json.Unmarshal(body, &one); err != nil {
			return nil, errors.New("payload must be a JSON object or array")
		}
		items = []map[string]any{one}
	}
	var out []Asset
	for _, it := range items {
		raw := strings.ToLower(str(it, "status", "severity", "level", "result", "state"))
		st := Warning
		switch raw {
		case "ok", "success", "succeeded", "resolved", "info", "information", "healthy", "up", "pass", "passed":
			st = OK
		case "critical", "error", "failed", "failure", "down", "high", "alert", "emergency":
			st = Critical
		}
		host := str(it, "hostname", "host", "device", "computer", "machine", "endpoint")
		msg := str(it, "message", "title", "description", "text", "summary", "msg")
		out = append(out, Asset{ExternalID: str(it, "id", "external_id"), Hostname: host, Name: host, Status: st,
			Detail: truncate(msg, 400), LastSeen: time.Now().Unix()})
	}
	return out, nil
}
