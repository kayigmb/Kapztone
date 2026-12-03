package notify

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kayigmb/chaintrack/backend/internal/auth"
	"github.com/kayigmb/chaintrack/backend/internal/mailtmpl"

	"github.com/kayigmb/chaintrack/backend/internal/logx"
)

// Mailer sends the e-mail copy of each notification to the organisation's
// active users.
//
// One loop in the API process, at-least-once: a crash between
// sending and marking sends that e-mail again. Move to its own worker with a
// provider's idempotency key if duplicates ever matter.
type Mailer struct {
	Pool *pgxpool.Pool
	Addr string // host:port
	Auth smtp.Auth
	// From is the envelope sender (a bare address); FromHeader is what the
	// recipient sees, e.g. ChainTrack <noreply@chaintrack.digital>.
	From       string
	FromHeader string
	// Send delivers one message; NewMailer sets it, tests replace it.
	Send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

// SMTP is a mail server and the login it needs; the sender every recipient
// sees comes from MAIL_FROM instead (a display name and address).
type SMTP struct {
	Host     string
	Port     string
	User     string // the login; empty with Password means no sign-in
	Password string
	FromName string // display name, e.g. ChainTrack
	FromAddr string // envelope sender, e.g. noreply@chaintrack.digital
	// TLS requires the connection to be encrypted (STARTTLS). Without a
	// server that offers no encryption is written to in plain text.
	TLS bool
}

func NewMailer(pool *pgxpool.Pool, s SMTP) *Mailer {
	header := (&mail.Address{Name: s.FromName, Address: s.FromAddr}).String()
	m := &Mailer{Pool: pool, Addr: net.JoinHostPort(s.Host, s.Port), From: s.FromAddr, FromHeader: header}
	if s.Password != "" {
		m.Auth = smtp.PlainAuth("", s.User, s.Password, s.Host)
	}
	m.Send = func(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
		return send(addr, a, from, to, msg, s.TLS)
	}
	return m
}

// send is smtp.SendMail, except that with requireTLS a server that does not
// offer STARTTLS is refused instead of being written to in plain text.
// STARTTLS only (port 587); add tls.Dial if a provider needs port 465.
func send(addr string, a smtp.Auth, from string, to []string, msg []byte, requireTLS bool) error {
	host, _, _ := net.SplitHostPort(addr)
	c, err := smtp.Dial(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return err
		}
	} else if requireTLS {
		return fmt.Errorf("mail server %s offers no encryption (STARTTLS); nothing was sent", addr)
	}
	if a != nil {
		if err := c.Auth(a); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// Run sends until ctx ends. A mail server that cannot be reached is not an
// error to give up on: notifications wait and stay visible in the app.
func (m *Mailer) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := m.SendPending(ctx); err != nil {
			logx.From(ctx).Warn("mailer: will retry", logx.KeyError, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(mailInterval):
		}
	}
}

// SendPending e-mails one batch of notifications that have not been sent yet.
//
// The batch is claimed (leased) in one statement, sent with no transaction or
// row lock held while the mail server talks, and the outcome written back in
// one statement.
func (m *Mailer) SendPending(ctx context.Context) error {
	batch, err := pendingMail(ctx, m.Pool)
	if err != nil || len(batch) == 0 {
		return err
	}
	claimed := make([]string, len(batch))
	for i, p := range batch {
		claimed[i] = p.id
	}
	var sent []string
	for _, p := range batch {
		// One message per person, greeted by name; nobody sees the others' addresses.
		// recipients may get it twice; track per recipient if that matters.
		for i, to := range p.to {
			if err := m.Send(m.Addr, m.Auth, m.From, []string{to}, m.message(to, p.names[i], p.message)); err != nil {
				// Keep what was sent, back this one off; the rest wait for the next round.
				return errors.Join(err, m.finish(ctx, claimed, sent, p.id))
			}
		}
		sent = append(sent, p.id)
	}
	return m.finish(ctx, claimed, sent, "")
}

// finish records a claimed batch in one statement: sent ones are e-mailed,
// failed (if not "") backs off (10 s, 20 s, 40 s, ...), and the rest are
// released for the next round.
func (m *Mailer) finish(ctx context.Context, claimed, sent []string, failed string) error {
	_, err := m.Pool.Exec(ctx,
		`UPDATE notifications SET
		   emailed_at    = CASE WHEN id = ANY($2::uuid[]) THEN now() ELSE emailed_at END,
		   mail_attempts = CASE WHEN id = NULLIF($3, '')::uuid THEN mail_attempts + 1 ELSE mail_attempts END,
		   mail_next_at  = CASE WHEN id = NULLIF($3, '')::uuid THEN now() + make_interval(secs => $4 * 2 ^ mail_attempts)
		                        WHEN id = ANY($2::uuid[]) THEN mail_next_at END
		 WHERE id = ANY($1::uuid[])`, claimed, sent, failed, mailInterval.Seconds())
	return err
}

type pendingNote struct {
	id, message string
	to, names   []string // same order
}

// pendingMail claims the next batch with its recipients: it leases the rows
// (mail_next_at moves mailLease ahead) in the same statement. SKIP LOCKED: two
// API processes never pick the same notification.
func pendingMail(ctx context.Context, db *pgxpool.Pool) ([]pendingNote, error) {
	rows, err := db.Query(ctx,
		`WITH c AS (
		 SELECT n.id, n.message, COALESCE(r.emails, '{}') AS emails, COALESCE(r.names, '{}') AS names, n.created_at
		 FROM notifications n
		 LEFT JOIN LATERAL (
		   SELECT array_agg(u.email::text ORDER BY u.email) AS emails, array_agg(u.name ORDER BY u.email) AS names
		   FROM userscope s JOIN users u ON u.id = s.user_id
		   WHERE s.organisation_id IS NOT DISTINCT FROM n.organisation_id AND NOT s.is_deleted
		     AND NOT u.is_deleted AND u.status = $3 AND u.email_notifications) r ON true
		 WHERE n.emailed_at IS NULL AND n.created_at > now() - make_interval(secs => $1) AND NOT n.is_deleted
		   AND n.mail_attempts < $4 AND (n.mail_next_at IS NULL OR n.mail_next_at <= now())
		 ORDER BY n.created_at LIMIT $2 FOR UPDATE OF n SKIP LOCKED),
		 lease AS (UPDATE notifications SET mail_next_at = now() + make_interval(secs => $5) FROM c WHERE notifications.id = c.id)
		 SELECT id::text, message, emails, names FROM c ORDER BY created_at`,
		mailMaxAge.Seconds(), mailBatch, auth.UserActive, mailMaxAttempts, mailLease.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingNote, error) {
		var p pendingNote
		err := row.Scan(&p.id, &p.message, &p.to, &p.names)
		return p, err
	})
}

// message builds one person's notification e-mail: the text the app
// already showed, greeted by name, plus its HTML twin. The preheader is
// stripped of line breaks.
func (m *Mailer) message(to, name, body string) []byte {
	text := mailtmpl.Letter(name, body+"\n\nSign in to ChainTrack to see the details.")
	html := mailtmpl.Render(mailtmpl.Page{
		Subject:    mailSubject,
		Preheader:  strings.NewReplacer("\r", " ", "\n", " ").Replace(body),
		Paragraphs: mailtmpl.Split(text),
	})
	return m.compose([]string{to}, mailSubject, text, html)
}

// compose builds a multipart e-mail: the plain-text body every client reads,
// and an HTML twin with the logo attached inline (cid:logo). The subject
// cannot carry a line break.
func (m *Mailer) compose(to []string, subject, text, html string) []byte {
	subject = strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)
	outer, inner := boundary(), boundary()
	return []byte("From: " + m.FromHeader + "\r\n" +
		"To: " + strings.Join(to, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=" + outer + "\r\n\r\n" +
		"--" + outer + "\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n" +
		"--" + outer + "\r\nContent-Type: multipart/related; boundary=" + inner + "\r\n\r\n" +
		"--" + inner + "\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html + "\r\n" +
		"--" + inner + "\r\nContent-Type: image/png\r\nContent-Transfer-Encoding: base64\r\n" +
		"Content-ID: <" + mailtmpl.LogoCID + ">\r\nContent-Disposition: inline; filename=\"logo.png\"\r\n\r\n" +
		mailtmpl.LogoPart + "\r\n" +
		"--" + inner + "--\r\n" +
		"--" + outer + "--\r\n")
}

// boundary is a random MIME part separator.
func boundary() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		copy(raw, []byte("chaintrack-fallback-boundary"))
	}
	return hex.EncodeToString(raw)
}

// SendOne e-mails one person now, outside the notification queue (an invitation).
func (m *Mailer) SendOne(to, subject, text, html string) error {
	return m.Send(m.Addr, m.Auth, m.From, []string{to}, m.compose([]string{to}, subject, text, html))
}
