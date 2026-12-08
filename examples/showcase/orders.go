// Package showcase has a small orders service for the example test of the
// README. The service has nothing that is specific to dokime: it gets its
// database, its HTTP client, its mailer, and its logger from the caller.
package showcase

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"strings"
)

// Schema creates the tables of the service.
const Schema = `
CREATE TABLE merchants (
	id             INTEGER PRIMARY KEY,
	name           TEXT NOT NULL,
	payout_account TEXT NOT NULL
);
CREATE TABLE products (
	id          INTEGER PRIMARY KEY,
	merchant_id INTEGER NOT NULL REFERENCES merchants (id),
	name        TEXT NOT NULL,
	price_cents INTEGER NOT NULL,
	stock       INTEGER NOT NULL
);
CREATE TABLE customers (
	id          INTEGER PRIMARY KEY,
	name        TEXT NOT NULL,
	email       TEXT NOT NULL,
	referred_by INTEGER REFERENCES customers (id)
);
CREATE TABLE orders (
	id              INTEGER PRIMARY KEY,
	idempotency_key TEXT NOT NULL UNIQUE,
	customer_id     INTEGER NOT NULL REFERENCES customers (id),
	amount_cents    INTEGER NOT NULL,
	status          TEXT NOT NULL,
	charge_id       TEXT
);
CREATE TABLE order_items (
	order_id   INTEGER NOT NULL REFERENCES orders (id),
	product_id INTEGER NOT NULL REFERENCES products (id),
	quantity   INTEGER NOT NULL
);`

// ReferralDiscountPercent is the discount for a customer that another
// customer referred.
const ReferralDiscountPercent = 10

// Item is 1 line of an order.
type Item struct {
	ProductID int64 `json:"product_id"`
	Quantity  int64 `json:"quantity"`
}

// OrderRequest is the body of POST /orders.
type OrderRequest struct {
	CustomerID int64  `json:"customer_id"`
	Items      []Item `json:"items"`
}

// Order is the answer of POST /orders.
type Order struct {
	ID          int64  `json:"id"`
	Status      string `json:"status"`
	AmountCents int64  `json:"amount_cents"`
}

// Charge is the body that the service sends to the payments service.
type Charge struct {
	AmountCents    int64  `json:"amount_cents"`
	Destination    string `json:"destination"`
	IdempotencyKey string `json:"idempotency_key"`
}

// Mailer sends 1 mail with an HTML body.
type Mailer interface {
	Send(ctx context.Context, to, subject, html string) error
}

// SMTPMailer sends each mail through an SMTP server.
type SMTPMailer struct {
	Addr string // The host and the port of the server.
	From string
	// Dial opens the connection to the server, for example the DialContext
	// method of a [net.Dialer].
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// TLS is the configuration of STARTTLS. If TLS is nil, the mailer sends
	// without TLS.
	TLS *tls.Config
	// Username and Password authenticate the mailer after STARTTLS. If
	// Username is empty, the mailer does not authenticate.
	Username, Password string
}

// Send sends 1 mail with an HTML body to the server of the mailer.
func (m SMTPMailer) Send(ctx context.Context, to, subject, html string) error {
	conn, err := m.Dial(ctx, "tcp", m.Addr)
	if err != nil {
		return err
	}
	host, _, _ := net.SplitHostPort(m.Addr)
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Close()
	if m.TLS != nil {
		if err = c.StartTLS(m.TLS); err != nil {
			return err
		}
	}
	if m.Username != "" {
		if err = c.Auth(smtp.PlainAuth("", m.Username, m.Password, host)); err != nil {
			return err
		}
	}
	if err = c.Mail(m.From); err != nil {
		return err
	}
	if err = c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: text/html; charset=utf-8\r\n\r\n%s\r\n", m.From, to, subject, html)
	if err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

type service struct {
	db     *sql.DB
	client *http.Client
	mailer Mailer
	log    *slog.Logger
}

// New returns the HTTP handler of the service. The service charges orders at
// https://payments.example and sends a receipt for each order.
func New(db *sql.DB, client *http.Client, mailer Mailer, log *slog.Logger) http.Handler {
	s := &service{db: db, client: client, mailer: mailer, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", s.createOrder)
	return mux
}

// errOutOfStock is the error of an item with less stock than its quantity.
var errOutOfStock = errors.New("out of stock")

func (s *service) createOrder(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req OrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Items) == 0 {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	key := r.Header.Get("Idempotency-Key")

	var email string
	var referredBy sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		"SELECT email, referred_by FROM customers WHERE id = ?", req.CustomerID).Scan(&email, &referredBy)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "unknown customer", http.StatusNotFound)
		return
	} else if err != nil {
		s.fail(w, r, "read customer", err)
		return
	}

	q, err := s.price(ctx, req.Items)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	amount := q.total
	if referredBy.Valid {
		amount = amount * (100 - ReferralDiscountPercent) / 100
	}

	if err = s.reserve(ctx, req.Items); errors.Is(err, errOutOfStock) {
		http.Error(w, "out of stock", http.StatusConflict)
		return
	} else if err != nil {
		s.fail(w, r, "reserve stock", err)
		return
	}

	id, err := s.insertOrder(ctx, key, req, amount)
	if err != nil {
		s.restock(ctx, req.Items)
		if strings.Contains(err.Error(), "UNIQUE") {
			http.Error(w, "order already exists", http.StatusConflict)
			return
		}
		s.fail(w, r, "insert order", err)
		return
	}

	chargeID, err := s.charge(ctx, Charge{AmountCents: amount, Destination: q.account, IdempotencyKey: key})
	if err != nil {
		s.restock(ctx, req.Items)
		_, _ = s.db.ExecContext(ctx, "UPDATE orders SET status = 'failed' WHERE id = ?", id)
		s.fail(w, r, "charge", err)
		return
	}
	if _, err = s.db.ExecContext(ctx,
		"UPDATE orders SET status = 'paid', charge_id = ? WHERE id = ?", chargeID, id); err != nil {
		s.fail(w, r, "save order", err)
		return
	}
	s.log.InfoContext(ctx, "order paid", "order", id, "charge", chargeID, "amount_cents", amount)

	// The receipt goes out in the background, after the answer.
	go func() {
		bg := context.WithoutCancel(ctx)
		var html strings.Builder
		mailErr := receiptHTML.Execute(&html, receipt{
			Order: id, Lines: q.lines, Total: fmt.Sprintf("%d.%02d", amount/100, amount%100),
		})
		if mailErr == nil {
			mailErr = s.mailer.Send(bg, email, fmt.Sprintf("Receipt for order %d", id), html.String())
		}
		if mailErr != nil {
			s.log.ErrorContext(bg, "send receipt", "error", mailErr.Error())
		}
	}()
	writeJSON(w, http.StatusCreated, Order{ID: id, Status: "paid", AmountCents: amount})
}

// charge charges the order and returns the ID of the charge. After an error
// of the payments service, charge tries 1 more time with the same idempotency
// key, so the payments service charges only once.
func (s *service) charge(ctx context.Context, c Charge) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	err := s.post(ctx, "https://payments.example/v1/charges", c, &out)
	var se statusError
	if errors.As(err, &se) && se.code >= http.StatusInternalServerError {
		s.log.WarnContext(ctx, "retry charge", "status", se.code)
		err = s.post(ctx, "https://payments.example/v1/charges", c, &out)
	}
	return out.ID, err
}

// receipt is the data of the HTML receipt.
type receipt struct {
	Order int64
	Lines []line
	Total string
}

// line is 1 line of a receipt.
type line struct {
	Name     string
	Quantity int64
}

//nolint:gochecknoglobals // A parsed template is read-only and safe for concurrent use.
var receiptHTML = template.Must(template.New("receipt").Parse(`<html><body>
<h1>Receipt for order {{.Order}}</h1>
<table>
{{range .Lines}}<tr class="item"><td class="product">{{.Name}}</td><td class="quantity">{{.Quantity}}</td></tr>
{{end}}</table>
<p>Total: <span class="total">{{.Total}}</span></p>
</body></html>`))

// quote is the price of the items of an order.
type quote struct {
	total   int64
	account string // The account of the merchant.
	lines   []line
}

// price returns the quote for the items. An order can have the products of
// only 1 merchant.
func (s *service) price(ctx context.Context, items []Item) (quote, error) {
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ProductID
	}
	idList, err := json.Marshal(ids)
	if err != nil {
		return quote{}, err
	}
	// A JSON function of SQLite turns the array of IDs into rows, so 1 query
	// reads all products.
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, merchant_id, name, price_cents FROM products WHERE id IN (SELECT value FROM json_each(?))",
		string(idList))
	if err != nil {
		return quote{}, err
	}
	defer rows.Close()
	type product struct {
		name  string
		price int64
	}
	products := map[int64]product{}
	merchant := int64(0)
	for rows.Next() {
		var id, merchantID int64
		var p product
		if err = rows.Scan(&id, &merchantID, &p.name, &p.price); err != nil {
			return quote{}, err
		}
		if merchant != 0 && merchantID != merchant {
			return quote{}, errors.New("an order can have the products of only 1 merchant")
		}
		merchant, products[id] = merchantID, p
	}
	if err = rows.Err(); err != nil {
		return quote{}, err
	}
	var q quote
	for _, it := range items {
		p, ok := products[it.ProductID]
		if !ok {
			return quote{}, fmt.Errorf("unknown product %d", it.ProductID)
		}
		q.total += p.price * it.Quantity
		q.lines = append(q.lines, line{Name: p.name, Quantity: it.Quantity})
	}
	err = s.db.QueryRowContext(ctx, "SELECT payout_account FROM merchants WHERE id = ?", merchant).Scan(&q.account)
	return q, err
}

// reserve takes the items out of the stock. If 1 item has not enough stock,
// reserve puts the items before it back and returns errOutOfStock.
func (s *service) reserve(ctx context.Context, items []Item) error {
	for i, it := range items {
		res, err := s.db.ExecContext(ctx,
			"UPDATE products SET stock = stock - ? WHERE id = ? AND stock >= ?",
			it.Quantity, it.ProductID, it.Quantity)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				err = errOutOfStock
			}
		}
		if err != nil {
			s.restock(ctx, items[:i])
			return err
		}
	}
	return nil
}

func (s *service) restock(ctx context.Context, items []Item) {
	for _, it := range items {
		_, _ = s.db.ExecContext(ctx, "UPDATE products SET stock = stock + ? WHERE id = ?", it.Quantity, it.ProductID)
	}
}

func (s *service) insertOrder(ctx context.Context, key string, req OrderRequest, amount int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		"INSERT INTO orders (idempotency_key, customer_id, amount_cents, status) VALUES (?, ?, ?, 'pending')",
		key, req.CustomerID, amount)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, it := range req.Items {
		if _, err = s.db.ExecContext(ctx,
			"INSERT INTO order_items (order_id, product_id, quantity) VALUES (?, ?, ?)",
			id, it.ProductID, it.Quantity); err != nil {
			return 0, err
		}
	}
	return id, nil
}

type statusError struct{ code int }

func (e statusError) Error() string { return fmt.Sprintf("status %d", e.code) }

func (s *service) post(ctx context.Context, url string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return statusError{code: resp.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (s *service) fail(w http.ResponseWriter, r *http.Request, step string, err error) {
	s.log.ErrorContext(r.Context(), "create order failed", "step", step, "error", err.Error())
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
