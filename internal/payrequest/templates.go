package payrequest

import (
	"fmt"
	"html"
	"strings"
	"time"
)

// RenderInput is everything a channel template may show.
type RenderInput struct {
	InvoiceID     string
	InvoiceNumber string
	CustomerName  string
	AmountMinor   int64
	DueDate       *time.Time
	BaseURL       string
	MultiBill     MultiBill
	HasMultiBill  bool
}

// Message is the rendered request per channel. Email carries subject/text/
// HTML; WhatsApp carries the text plus provider template params; SMS carries
// the short text.
type Message struct {
	Subject      string            `json:"subject,omitempty"`
	Text         string            `json:"text"`
	HTML         string            `json:"html,omitempty"`
	SMS          string            `json:"sms,omitempty"`
	WATemplate   string            `json:"wa_template,omitempty"`
	WAParams     map[string]string `json:"wa_params,omitempty"`
	WAParamOrder []string          `json:"wa_param_order,omitempty"`
}

func displayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "Customer"
	}
	return name
}

func payURL(baseURL, invoiceID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return base + "/pay/" + invoiceID
}

func dueLabel(due *time.Time) string {
	if due == nil || due.IsZero() {
		return ""
	}
	return due.Format("02 Jan 2006")
}

func amountLabel(minor int64) string { return moneyINR(minor) }

// RenderMessage builds the per-channel request. The public pay link, amount
// and due date are present in every channel; SMS uses the shortest form.
func RenderMessage(in RenderInput, channel string) Message {
	name := displayName(in.CustomerName)
	number := in.InvoiceNumber
	if number == "" {
		number = in.InvoiceID
	}
	amount := amountLabel(in.AmountMinor)
	due := dueLabel(in.DueDate)
	link := payURL(in.BaseURL, in.InvoiceID)
	mbLine := ""
	if in.HasMultiBill {
		mbLine = fmt.Sprintf("Combined bill %s: INR %s open across bills.",
			in.MultiBill.LinkCode, in.MultiBill.OpenBalanceIN)
	}

	dueText := ""
	dueSMS := ""
	if due != "" {
		dueText = fmt.Sprintf(" due on %s", due)
		dueSMS = fmt.Sprintf(" due %s", due)
	}
	mbText := ""
	if mbLine != "" {
		mbText = "\n" + mbLine
	}

	switch channel {
	case ChannelWhatsApp:
		text := fmt.Sprintf("Dear %s, payment of INR %s for invoice #%s%s. Pay securely: %s%s",
			name, amount, number, dueText, link, mbText)
		return Message{
			Text:       text,
			WATemplate: TemplateName,
			WAParams: map[string]string{
				"customer_name":  name,
				"invoice_number": number,
				"amount":         amount,
				"due_date":       due,
				"pay_url":        link,
				"link_code":      in.MultiBill.LinkCode,
				"link_balance":   in.MultiBill.OpenBalanceIN,
			},
			WAParamOrder: []string{"customer_name", "invoice_number", "amount", "due_date", "pay_url"},
		}
	case ChannelSMS:
		short := link
		short = strings.TrimPrefix(short, "https://")
		short = strings.TrimPrefix(short, "http://")
		text := fmt.Sprintf("Avandab: INR %s for inv #%s%s. Pay: %s", amount, number, dueSMS, short)
		return Message{Text: text, SMS: text}
	default:
		subject := fmt.Sprintf("Payment request for invoice #%s", number)
		text := fmt.Sprintf("Dear %s,\n\nThis is a payment request for invoice #%s.\n\nAmount due: INR %s\n%s\nPay securely online: %s\n%s\nThank you for your business.",
			name, number, amount, dueLine(due), link, mbLine)
		return Message{Subject: subject, Text: text, HTML: emailHTML(name, number, amount, due, link, mbLine)}
	}
}

func dueLine(due string) string {
	if due == "" {
		return ""
	}
	return "Due date: " + due + "\n"
}

func emailHTML(name, number, amount, due, link, mbLine string) string {
	dueRow := ""
	if due != "" {
		dueRow = fmt.Sprintf(`<tr><td style="padding:6px 0;color:#94a3b8;">Due date</td><td style="padding:6px 0;text-align:right;font-weight:600;">%s</td></tr>`, html.EscapeString(due))
	}
	mbRow := ""
	if mbLine != "" {
		mbRow = fmt.Sprintf(`<p style="color:#94a3b8;font-size:13px;margin:12px 0 0 0;">%s</p>`, html.EscapeString(mbLine))
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html>
<head><meta charset="utf-8"></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;background:#0f172a;color:#f8fafc;padding:24px;margin:0;">
  <div style="max-width:600px;margin:0 auto;background:#1e293b;border-radius:12px;border:1px solid #334155;padding:32px;">
    <h1 style="color:#38bdf8;font-size:22px;margin:0 0 20px 0;">Payment request</h1>
    <p style="color:#cbd5e1;font-size:14px;">Dear %s,</p>
    <p style="color:#cbd5e1;font-size:14px;">Invoice <strong>#%s</strong> is awaiting payment.</p>
    <table style="width:100%%;border-collapse:collapse;font-size:14px;color:#cbd5e1;margin:16px 0;">
      <tr><td style="padding:6px 0;color:#94a3b8;">Amount due</td><td style="padding:6px 0;text-align:right;font-weight:bold;color:#4ade80;font-size:16px;">INR %s</td></tr>
      %s
    </table>
    %s
    <a href="%s" style="display:inline-block;background:#0284c7;color:#fff;padding:12px 24px;border-radius:6px;text-decoration:none;font-weight:600;font-size:14px;margin-top:12px;">Pay securely</a>
    <p style="color:#64748b;font-size:12px;margin-top:24px;">If the button does not work, open %s</p>
  </div>
</body>
</html>`, html.EscapeString(name), html.EscapeString(number), html.EscapeString(amount), dueRow, mbRow,
		html.EscapeString(link), html.EscapeString(link))
}
