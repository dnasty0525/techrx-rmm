package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dnasty0525/techrx-rmm/internal/store"
)

// ---------- plans ----------

func (s *Server) handleListPlans(w http.ResponseWriter, r *http.Request) {
	out := []store.Plan{}
	s.db.View(func(st *store.State) {
		for _, id := range sortedKeys(st.Plans) {
			out = append(out, *st.Plans[id])
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleSavePlan(w http.ResponseWriter, r *http.Request) {
	var in store.Plan
	if err := readJSON(r, &in); err != nil || in.Name == "" {
		writeErr(w, 400, "name required")
		return
	}
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		if id == 0 {
			id = st.NextID("plan")
		} else if st.Plans[id] == nil {
			return errors.New("not found")
		}
		in.ID = id
		st.Plans[id] = &in
		return nil
	})
	if err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	s.audit(r, "plan_save", in.Name, "")
	writeJSON(w, 200, map[string]int64{"id": id})
}

func (s *Server) handleDeletePlan(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	err := s.db.Update(func(st *store.State) error {
		for _, c := range st.Clients {
			if c.PlanID == id {
				return errors.New("plan is assigned to " + c.Name)
			}
		}
		delete(st.Plans, id)
		return nil
	})
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---------- usage tracking ----------

// recordUsage keeps today's billable device counts per client up to date.
func (s *Server) recordUsage(now time.Time) {
	if now.Minute()%10 != 0 {
		return
	}
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	day := dayKey(now)
	s.db.Update(func(st *store.State) error {
		counts := map[int64]*store.UsageDay{}
		for _, d := range st.Devices {
			if !d.Billable || d.LastSeen < dayStart {
				continue
			}
			u := counts[d.ClientID]
			if u == nil {
				u = &store.UsageDay{ClientID: d.ClientID, Day: day}
				counts[d.ClientID] = u
			}
			if d.Role == "server" {
				u.Servers++
			} else {
				u.Workstations++
			}
		}
		for cid, u := range counts {
			k := fmt.Sprintf("%d:%s", cid, day)
			if old := st.Usage[k]; old != nil {
				u.Workstations = max(u.Workstations, old.Workstations)
				u.Servers = max(u.Servers, old.Servers)
			}
			st.Usage[k] = u
		}
		// keep 2 years
		cut := dayKey(now.AddDate(-2, 0, 0))
		for k, u := range st.Usage {
			if u.Day < cut {
				delete(st.Usage, k)
			}
		}
		return nil
	})
}

func monthBounds(month string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		return t, t, errors.New("month must be YYYY-MM")
	}
	return t, t.AddDate(0, 1, 0), nil
}

type usageSummary struct {
	ClientID         int64   `json:"client_id"`
	ClientName       string  `json:"client_name"`
	Month            string  `json:"month"`
	PeakWorkstations int     `json:"peak_workstations"`
	PeakServers      int     `json:"peak_servers"`
	DeviceDays       int     `json:"device_days"`
	BillableHours    float64 `json:"billable_hours"`
	UninvoicedHours  float64 `json:"uninvoiced_hours"`
	PlanName         string  `json:"plan_name"`
	Estimate         float64 `json:"estimate"`
}

func usageForLocked(st *store.State, clientID int64, month string, from, to time.Time) usageSummary {
	u := usageSummary{ClientID: clientID, ClientName: clientName(st, clientID), Month: month}
	fromDay, toDay := dayKey(from), dayKey(to)
	for _, d := range st.Usage {
		if d.ClientID == clientID && d.Day >= fromDay && d.Day < toDay {
			u.PeakWorkstations = max(u.PeakWorkstations, d.Workstations)
			u.PeakServers = max(u.PeakServers, d.Servers)
			u.DeviceDays += d.Workstations + d.Servers
		}
	}
	for _, te := range st.TimeEntries {
		if te.ClientID == clientID && te.Billable && te.Date >= from.Unix() && te.Date < to.Unix() {
			u.BillableHours += float64(te.Minutes) / 60
			if te.InvoiceID == 0 {
				u.UninvoicedHours += float64(te.Minutes) / 60
			}
		}
	}
	u.BillableHours, u.UninvoicedHours = round2(u.BillableHours), round2(u.UninvoicedHours)
	if c := st.Clients[clientID]; c != nil {
		if p := st.Plans[c.PlanID]; p != nil {
			u.PlanName = p.Name
			lines := planLines(p, u.PeakWorkstations, u.PeakServers, u.UninvoicedHours)
			for _, l := range lines {
				u.Estimate += l.Amount
			}
			u.Estimate = round2(u.Estimate)
		}
	}
	return u
}

func planLines(p *store.Plan, ws, srv int, hours float64) []store.InvoiceLine {
	var lines []store.InvoiceLine
	add := func(desc string, qty, unit float64) {
		if qty > 0 && unit > 0 {
			lines = append(lines, store.InvoiceLine{Description: desc, Qty: round2(qty), Unit: unit, Amount: round2(qty * unit)})
		}
	}
	add(p.Name+" — base service", 1, p.BaseMonthly)
	add("Managed workstations", float64(ws), p.PerWorkstation)
	add("Managed servers", float64(srv), p.PerServer)
	billable := math.Max(0, hours-p.IncludedHours)
	add(fmt.Sprintf("Technical labor (%.2f h, %.1f h included)", hours, p.IncludedHours), billable, p.HourlyRate)
	return lines
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	month := r.URL.Query().Get("month")
	if month == "" {
		month = time.Now().Format("2006-01")
	}
	from, to, err := monthBounds(month)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	client := qInt(r, "client", 0)
	out := []usageSummary{}
	s.db.View(func(st *store.State) {
		for _, cid := range sortedKeys(st.Clients) {
			if client == 0 || cid == client {
				out = append(out, usageForLocked(st, cid, month, from, to))
			}
		}
	})
	writeJSON(w, 200, out)
}

// ---------- invoices ----------

func (s *Server) generateInvoices(month string, onlyClient int64) ([]int64, []string) {
	from, to, err := monthBounds(month)
	if err != nil {
		return nil, []string{err.Error()}
	}
	var ids []int64
	var skipped []string
	s.db.Update(func(st *store.State) error {
		for _, cid := range sortedKeys(st.Clients) {
			c := st.Clients[cid]
			if onlyClient != 0 && cid != onlyClient {
				continue
			}
			p := st.Plans[c.PlanID]
			if p == nil {
				skipped = append(skipped, c.Name+": no plan assigned")
				continue
			}
			exists := false
			for _, inv := range st.Invoices {
				if inv.ClientID == cid && inv.PeriodStart == dayKey(from) && inv.Status != "void" {
					exists = true
				}
			}
			if exists {
				skipped = append(skipped, c.Name+": invoice already exists for "+month)
				continue
			}
			u := usageForLocked(st, cid, month, from, to)
			lines := planLines(p, u.PeakWorkstations, u.PeakServers, u.UninvoicedHours)
			if len(lines) == 0 {
				skipped = append(skipped, c.Name+": nothing to bill")
				continue
			}
			inv := &store.Invoice{ID: st.NextID("invoice"), ClientID: cid, PeriodStart: dayKey(from), PeriodEnd: dayKey(to.AddDate(0, 0, -1)),
				Lines: lines, Currency: st.Settings.Currency, Status: "draft", Provider: c.BillingProvider, Created: time.Now().Unix(),
				DueAt: time.Now().AddDate(0, 0, st.Settings.InvoiceDueDays).Unix()}
			inv.Number = fmt.Sprintf("INV-%s-%04d", from.Format("200601"), inv.ID)
			for _, l := range lines {
				inv.Subtotal += l.Amount
			}
			inv.Subtotal = round2(inv.Subtotal)
			inv.Tax = round2(inv.Subtotal * st.Settings.TaxPercent / 100)
			inv.Total = round2(inv.Subtotal + inv.Tax)
			st.Invoices[inv.ID] = inv
			for _, te := range st.TimeEntries {
				if te.ClientID == cid && te.Billable && te.InvoiceID == 0 && te.Date < to.Unix() {
					te.InvoiceID = inv.ID
				}
			}
			ids = append(ids, inv.ID)
		}
		return nil
	})
	return ids, skipped
}

func (s *Server) handleGenerateInvoices(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Month    string `json:"month"`
		ClientID int64  `json:"client_id"`
	}
	readJSON(r, &in)
	if in.Month == "" {
		in.Month = time.Now().AddDate(0, -1, 0).Format("2006-01")
	}
	ids, skipped := s.generateInvoices(in.Month, in.ClientID)
	s.audit(r, "invoices_generate", in.Month, fmt.Sprintf("%d created", len(ids)))
	if skipped == nil {
		skipped = []string{}
	}
	writeJSON(w, 200, map[string]any{"created": ids, "skipped": skipped})
}

// autoInvoice runs on the 1st of the month at 06:00 for the previous month.
func (s *Server) autoInvoice(now time.Time) {
	if now.Day() != 1 || now.Hour() != 6 || now.Minute() != 0 {
		return
	}
	var auto, send bool
	s.db.View(func(st *store.State) { auto, send = st.Settings.AutoInvoice, st.Settings.AutoSendInvoices })
	if !auto {
		return
	}
	ids, _ := s.generateInvoices(now.AddDate(0, -1, 0).Format("2006-01"), 0)
	if send {
		for _, id := range ids {
			if err := s.sendInvoice(id, ""); err != nil {
				log.Printf("auto-send invoice %d: %v", id, err)
			}
		}
	}
}

func (s *Server) handleListInvoices(w http.ResponseWriter, r *http.Request) {
	client := qInt(r, "client", 0)
	type row struct {
		store.Invoice
		ClientName string `json:"client_name"`
	}
	out := []row{}
	s.db.View(func(st *store.State) {
		ids := sortedKeys(st.Invoices)
		for i := len(ids) - 1; i >= 0; i-- {
			inv := st.Invoices[ids[i]]
			if client == 0 || inv.ClientID == client {
				out = append(out, row{Invoice: *inv, ClientName: clientName(st, inv.ClientID)})
			}
		}
	})
	writeJSON(w, 200, out)
}

func (s *Server) handleGetInvoice(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var inv *store.Invoice
	s.db.View(func(st *store.State) {
		if x := st.Invoices[id]; x != nil {
			c := *x
			inv = &c
		}
	})
	if inv == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, inv)
}

func (s *Server) handleInvoiceAction(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	action := r.PathValue("action")
	var err error
	switch action {
	case "send":
		var in struct {
			Provider string `json:"provider"`
		}
		readJSON(r, &in)
		err = s.sendInvoice(id, in.Provider)
	case "mark-paid", "void":
		err = s.db.Update(func(st *store.State) error {
			inv := st.Invoices[id]
			if inv == nil {
				return errors.New("not found")
			}
			if action == "void" {
				if inv.Status == "paid" {
					return errors.New("cannot void a paid invoice")
				}
				inv.Status = "void"
				for _, te := range st.TimeEntries { // release labor for re-billing
					if te.InvoiceID == id {
						te.InvoiceID = 0
					}
				}
			} else {
				inv.Status, inv.PaidAt = "paid", time.Now().Unix()
			}
			return nil
		})
	default:
		err = errors.New("unknown action")
	}
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.audit(r, "invoice_"+action, fmt.Sprint(id), "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// sendInvoice pushes a draft to Stripe or PayPal (or emails it for manual).
func (s *Server) sendInvoice(id int64, provider string) error {
	var inv store.Invoice
	var c store.Client
	var set store.Settings
	var ok bool
	s.db.View(func(st *store.State) {
		if x := st.Invoices[id]; x != nil {
			inv, ok = *x, true
			if cc := st.Clients[x.ClientID]; cc != nil {
				c = *cc
			}
		}
		set = st.Settings
	})
	if !ok {
		return errors.New("not found")
	}
	if inv.Status != "draft" {
		return errors.New("only draft invoices can be sent")
	}
	if provider == "" {
		provider = c.BillingProvider
	}
	email := c.BillingEmail
	if email == "" {
		email = c.ContactEmail
	}
	if email == "" {
		return errors.New("client has no billing email")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var extID, extURL, custID string
	var err error
	switch provider {
	case "stripe":
		extID, extURL, custID, err = stripeSend(ctx, set, c, email, inv)
	case "paypal":
		extID, extURL, err = paypalSend(ctx, set, c, email, inv)
	default:
		provider = "manual"
		if set.SMTPHost == "" {
			err = errors.New("manual invoices are emailed; configure SMTP first")
		} else {
			err = sendEmail(set, []string{email}, fmt.Sprintf("Invoice %s from %s", inv.Number, set.CompanyName), invoiceText(set, c, inv))
		}
	}
	s.db.Update(func(st *store.State) error {
		x := st.Invoices[id]
		if x == nil {
			return nil
		}
		if err != nil {
			x.Error = truncate(err.Error(), 500)
			return nil
		}
		x.Status, x.Provider, x.ExternalID, x.ExternalURL, x.Error = "sent", provider, extID, extURL, ""
		if custID != "" {
			if cc := st.Clients[x.ClientID]; cc != nil {
				cc.StripeCustomerID = custID
			}
		}
		return nil
	})
	return err
}

func invoiceText(set store.Settings, c store.Client, inv store.Invoice) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nInvoice %s\nBill to: %s\nPeriod: %s to %s\nDue: %s\n\n", set.CompanyName, inv.Number, c.Name,
		inv.PeriodStart, inv.PeriodEnd, time.Unix(inv.DueAt, 0).Format("Jan 2, 2006"))
	for _, l := range inv.Lines {
		fmt.Fprintf(&b, "%-50s %6.2f x %8.2f = %10.2f\n", l.Description, l.Qty, l.Unit, l.Amount)
	}
	fmt.Fprintf(&b, "\nSubtotal: %.2f %s\nTax: %.2f\nTotal: %.2f %s\n", inv.Subtotal, inv.Currency, inv.Tax, inv.Total, inv.Currency)
	return b.String()
}

// ---------- Stripe ----------

const stripeAPI = "https://api.stripe.com/v1"

func stripeCall(ctx context.Context, key, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, stripeAPI+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Stripe-Version", "2024-06-20")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(data, &e)
		return fmt.Errorf("stripe %s %s: %d %s", method, path, resp.StatusCode, e.Error.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func cents(v float64) string { return strconv.FormatInt(int64(math.Round(v*100)), 10) }

func stripeSend(ctx context.Context, set store.Settings, c store.Client, email string, inv store.Invoice) (id, hostedURL, custID string, err error) {
	if set.StripeSecretKey == "" {
		return "", "", "", errors.New("Stripe secret key not configured")
	}
	key := set.StripeSecretKey
	custID = c.StripeCustomerID
	if custID == "" {
		var cust struct{ ID string }
		err = stripeCall(ctx, key, "POST", "/customers", url.Values{"name": {c.Name}, "email": {email},
			"metadata[rmm_client_id]": {fmt.Sprint(c.ID)}}, &cust)
		if err != nil {
			return
		}
		custID = cust.ID
	}
	cur := strings.ToLower(inv.Currency)
	var si struct {
		ID               string `json:"id"`
		HostedInvoiceURL string `json:"hosted_invoice_url"`
	}
	err = stripeCall(ctx, key, "POST", "/invoices", url.Values{
		"customer": {custID}, "collection_method": {"send_invoice"}, "currency": {cur},
		"days_until_due": {fmt.Sprint(max(set.InvoiceDueDays, 1))}, "auto_advance": {"false"},
		"description":              {fmt.Sprintf("%s — service period %s to %s", inv.Number, inv.PeriodStart, inv.PeriodEnd)},
		"metadata[rmm_invoice_id]": {fmt.Sprint(inv.ID)}, "pending_invoice_items_behavior": {"exclude"},
	}, &si)
	if err != nil {
		return
	}
	lines := inv.Lines
	if inv.Tax > 0 {
		lines = append(append([]store.InvoiceLine{}, lines...), store.InvoiceLine{Description: "Sales tax", Qty: 1, Unit: inv.Tax, Amount: inv.Tax})
	}
	for _, l := range lines {
		desc := l.Description
		if l.Qty != 1 {
			desc = fmt.Sprintf("%s (%.2f × %.2f)", l.Description, l.Qty, l.Unit)
		}
		if err = stripeCall(ctx, key, "POST", "/invoiceitems", url.Values{"customer": {custID}, "invoice": {si.ID},
			"amount": {cents(l.Amount)}, "currency": {cur}, "description": {desc}}, nil); err != nil {
			return
		}
	}
	if err = stripeCall(ctx, key, "POST", "/invoices/"+si.ID+"/finalize", url.Values{}, &si); err != nil {
		return
	}
	if err = stripeCall(ctx, key, "POST", "/invoices/"+si.ID+"/send", url.Values{}, &si); err != nil {
		return
	}
	return si.ID, si.HostedInvoiceURL, custID, nil
}

// handleStripeWebhook marks invoices paid/void. Configure the endpoint in
// Stripe for invoice.paid and invoice.voided events.
func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var secret string
	s.db.View(func(st *store.State) { secret = st.Settings.StripeWebhookSecret })
	if secret == "" || !verifyStripeSig(secret, r.Header.Get("Stripe-Signature"), body, time.Now()) {
		writeErr(w, 400, "bad signature")
		return
	}
	var ev struct {
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID string `json:"id"`
			} `json:"object"`
		} `json:"data"`
	}
	json.Unmarshal(body, &ev)
	status := map[string]string{"invoice.paid": "paid", "invoice.voided": "void", "invoice.marked_uncollectible": "void"}[ev.Type]
	if status != "" {
		s.db.Update(func(st *store.State) error {
			for _, inv := range st.Invoices {
				if inv.Provider == "stripe" && inv.ExternalID == ev.Data.Object.ID {
					inv.Status = status
					if status == "paid" {
						inv.PaidAt = time.Now().Unix()
					}
				}
			}
			return nil
		})
	}
	writeJSON(w, 200, map[string]bool{"received": true})
}

func verifyStripeSig(secret, header string, body []byte, now time.Time) bool {
	var ts string
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || math.Abs(float64(now.Unix()-t)) > 300 {
		return false
	}
	want := hmacSHA256Hex([]byte(secret), []byte(ts+"."+string(body)))
	for _, sg := range sigs {
		if constEq(sg, want) {
			return true
		}
	}
	return false
}

// ---------- PayPal Invoicing v2 ----------

func paypalBase(set store.Settings) string {
	if set.PayPalSandbox {
		return "https://api-m.sandbox.paypal.com"
	}
	return "https://api-m.paypal.com"
}

func paypalToken(ctx context.Context, set store.Settings) (string, error) {
	if set.PayPalClientID == "" || set.PayPalSecret == "" {
		return "", errors.New("PayPal credentials not configured")
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", paypalBase(set)+"/v1/oauth2/token", strings.NewReader("grant_type=client_credentials"))
	req.SetBasicAuth(set.PayPalClientID, set.PayPalSecret)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error_description"`
	}
	json.NewDecoder(resp.Body).Decode(&tok)
	if tok.AccessToken == "" {
		return "", fmt.Errorf("paypal auth failed: %s", tok.Error)
	}
	return tok.AccessToken, nil
}

func paypalCall(ctx context.Context, set store.Settings, tok, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = strings.NewReader(string(b))
	}
	req, _ := http.NewRequestWithContext(ctx, method, paypalBase(set)+path, rdr)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "return=representation")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("paypal %s %s: %d %s", method, path, resp.StatusCode, truncate(string(data), 300))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func paypalSend(ctx context.Context, set store.Settings, c store.Client, email string, inv store.Invoice) (string, string, error) {
	tok, err := paypalToken(ctx, set)
	if err != nil {
		return "", "", err
	}
	money := func(v float64) map[string]string {
		return map[string]string{"currency_code": inv.Currency, "value": fmt.Sprintf("%.2f", v)}
	}
	items := []map[string]any{}
	for _, l := range inv.Lines {
		items = append(items, map[string]any{"name": truncate(l.Description, 190), "quantity": fmt.Sprintf("%g", l.Qty), "unit_amount": money(l.Unit)})
	}
	if inv.Tax > 0 {
		items = append(items, map[string]any{"name": "Sales tax", "quantity": "1", "unit_amount": money(inv.Tax)})
	}
	body := map[string]any{
		"detail": map[string]any{"invoice_number": inv.Number, "currency_code": inv.Currency,
			"note":         fmt.Sprintf("Managed IT services %s to %s", inv.PeriodStart, inv.PeriodEnd),
			"payment_term": map[string]string{"due_date": time.Unix(inv.DueAt, 0).Format("2006-01-02")}},
		"invoicer":           map[string]any{"name": map[string]string{"business_name": set.CompanyName}},
		"primary_recipients": []any{map[string]any{"billing_info": map[string]any{"email_address": email, "name": map[string]string{"business_name": c.Name}}}},
		"items":              items,
	}
	var created struct {
		ID   string `json:"id"`
		Href string `json:"href"`
	}
	if err := paypalCall(ctx, set, tok, "POST", "/v2/invoicing/invoices", body, &created); err != nil {
		return "", "", err
	}
	if created.ID == "" && created.Href != "" {
		created.ID = created.Href[strings.LastIndex(created.Href, "/")+1:]
	}
	if created.ID == "" {
		return "", "", errors.New("paypal did not return an invoice id")
	}
	if err := paypalCall(ctx, set, tok, "POST", "/v2/invoicing/invoices/"+created.ID+"/send", map[string]any{"send_to_invoicer": false}, nil); err != nil {
		return created.ID, "", err
	}
	var detail struct {
		Detail struct {
			Metadata struct {
				RecipientViewURL string `json:"recipient_view_url"`
			} `json:"metadata"`
		} `json:"detail"`
	}
	paypalCall(ctx, set, tok, "GET", "/v2/invoicing/invoices/"+created.ID, nil, &detail)
	return created.ID, detail.Detail.Metadata.RecipientViewURL, nil
}

// pollPayments reconciles sent invoices with the payment providers (works
// even when webhooks can't reach the server).
func (s *Server) pollPayments() {
	type pending struct {
		id       int64
		provider string
		ext      string
	}
	var list []pending
	var set store.Settings
	s.db.View(func(st *store.State) {
		set = st.Settings
		for _, inv := range st.Invoices {
			if inv.Status == "sent" && inv.ExternalID != "" {
				list = append(list, pending{inv.ID, inv.Provider, inv.ExternalID})
			}
		}
	})
	if len(list) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
	defer cancel()
	var ppTok string
	for _, p := range list {
		status := ""
		switch p.provider {
		case "stripe":
			if set.StripeSecretKey == "" {
				continue
			}
			var si struct{ Status string }
			if stripeCall(ctx, set.StripeSecretKey, "GET", "/invoices/"+p.ext, nil, &si) == nil {
				status = map[string]string{"paid": "paid", "void": "void", "uncollectible": "void"}[si.Status]
			}
		case "paypal":
			if ppTok == "" {
				t, err := paypalToken(ctx, set)
				if err != nil {
					continue
				}
				ppTok = t
			}
			var pi struct{ Status string }
			if paypalCall(ctx, set, ppTok, "GET", "/v2/invoicing/invoices/"+p.ext, nil, &pi) == nil {
				status = map[string]string{"PAID": "paid", "MARKED_AS_PAID": "paid", "CANCELLED": "void"}[pi.Status]
			}
		}
		if status != "" {
			s.db.Update(func(st *store.State) error {
				if inv := st.Invoices[p.id]; inv != nil && inv.Status == "sent" {
					inv.Status = status
					if status == "paid" {
						inv.PaidAt = time.Now().Unix()
					}
				}
				return nil
			})
		}
	}
}

// ---------- printable invoice ----------

var invoiceTmpl = template.Must(template.New("inv").Funcs(template.FuncMap{
	"money": func(v float64) string { return fmt.Sprintf("%.2f", v) },
	"date":  func(t int64) string { return time.Unix(t, 0).Format("Jan 2, 2006") },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><title>{{.Inv.Number}}</title>
<style>body{font-family:system-ui,sans-serif;color:#111;max-width:800px;margin:40px auto;padding:0 20px}
h1{margin:0}table{width:100%;border-collapse:collapse;margin-top:24px}th,td{padding:8px;border-bottom:1px solid #ddd;text-align:left}
td.n,th.n{text-align:right}.tot td{border:0;font-weight:600}.muted{color:#666}.row{display:flex;justify-content:space-between;margin-top:24px}
@media print{button{display:none}}</style></head><body>
<button onclick="print()">Print / Save PDF</button>
<div class="row"><div><h1>{{.Company}}</h1><div class="muted">Invoice {{.Inv.Number}}</div></div>
<div style="text-align:right"><div>Issued {{date .Inv.Created}}</div><div>Due {{date .Inv.DueAt}}</div><div>Status: <b>{{.Inv.Status}}</b></div></div></div>
<div class="row"><div><div class="muted">Bill to</div><b>{{.Client.Name}}</b><div>{{.Client.BillingEmail}}</div></div>
<div style="text-align:right"><div class="muted">Service period</div>{{.Inv.PeriodStart}} – {{.Inv.PeriodEnd}}</div></div>
<table><tr><th>Description</th><th class="n">Qty</th><th class="n">Unit</th><th class="n">Amount</th></tr>
{{range .Inv.Lines}}<tr><td>{{.Description}}</td><td class="n">{{.Qty}}</td><td class="n">{{money .Unit}}</td><td class="n">{{money .Amount}}</td></tr>{{end}}
<tr class="tot"><td></td><td></td><td class="n">Subtotal</td><td class="n">{{money .Inv.Subtotal}}</td></tr>
<tr class="tot"><td></td><td></td><td class="n">Tax</td><td class="n">{{money .Inv.Tax}}</td></tr>
<tr class="tot"><td></td><td></td><td class="n">Total ({{.Inv.Currency}})</td><td class="n">{{money .Inv.Total}}</td></tr></table>
{{if .Inv.ExternalURL}}<p><a href="{{.Inv.ExternalURL}}">Pay online</a></p>{{end}}
</body></html>`))

func (s *Server) handleInvoiceHTML(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var data map[string]any
	s.db.View(func(st *store.State) {
		inv := st.Invoices[id]
		if inv == nil {
			return
		}
		c := store.Client{}
		if x := st.Clients[inv.ClientID]; x != nil {
			c = *x
		}
		data = map[string]any{"Inv": *inv, "Client": c, "Company": st.Settings.CompanyName}
	})
	if data == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	invoiceTmpl.Execute(w, data)
}
