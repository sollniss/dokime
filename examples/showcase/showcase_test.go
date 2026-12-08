// Package showcase_test shows most features of dokime in 1 test of a small
// orders service. The README links to this file.
package showcase_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/examples/showcase"
	"github.com/sollniss/dokime/fixture"
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/sqlstore"
	"github.com/sollniss/dokime/x/htmlq"
	"github.com/sollniss/dokime/x/jsonq"
	"github.com/sollniss/dokime/x/mailenv"
)

// Resp is the response type of the tests: the response of httpenv, the JSON
// assertions of jsonq, and 1 assertion of the orders service. With
// SentRequestsAs, the Sent method of Resp returns the sent request as *SentReq.
type Resp struct {
	httpenv.ResponseBase[*Resp]
	httpenv.SentRequestsAs[*Resp, *SentReq]
	jsonq.JSONExt[*Resp]
}

// SentReq is the type of the sent requests of Resp: the base of httpenv and
// the JSON assertions of jsonq on the request body.
type SentReq struct {
	httpenv.SentRequestBase[*SentReq]
	jsonq.JSONExt[*SentReq]
}

// Paid checks that the answer is a new order with the status "paid" and the
// amount. A failure points to the line that calls Paid.
func (r *Resp) Paid(amountCents int64) *Resp {
	r.Response.T.Helper()
	return r.Status(http.StatusCreated).
		JSON("status").String("paid").
		JSON("amount_cents").Int(amountCents)
}

// Receipt is the type of the receipt mails: the base of the package mailenv.
// With PartsAs, the parts of the mail, for example the HTML part of the mail,
// have the type *ReceiptBody.
type Receipt struct {
	mailenv.MessageBase[*Receipt]
	mailenv.PartsAs[*Receipt, *ReceiptBody]
}

// ReceiptBody is the type of the parts of a receipt: the base of the package
// mailenv and the HTML assertions of the package htmlq. The mixins work on any
// protocol, not only on HTTP.
type ReceiptBody struct {
	mailenv.PartBase[*ReceiptBody]
	htmlq.HTMLExt[*ReceiptBody]
}

// Session is the session of the tests. The mixins add methods to it:
// CallsAs adds HTTPUpstream and Egress, with calls of the type *Resp.
// DBMixin adds DB. MessagesAs adds MailUpstream, with mails of the type *Receipt.
type Session struct {
	dokime.SessionBase[*Session]
	httpenv.CallsAs[*Resp]
	sqlstore.DBMixin
	mailenv.MessagesAs[*Receipt]

	App httpenv.AppOf[*httpenv.DefaultRequest[*Resp], *Resp]
}

// env is the environment of all tests of the package.
var env *dokime.EnvironmentOf[*Session]

// The rows of the tables, for fixtures.
type (
	Merchant struct {
		ID            int64
		Name          string
		PayoutAccount string
	}
	Product struct {
		ID, MerchantID    int64
		Name              string
		PriceCents, Stock int64
	}
	Customer struct {
		ID, ReferredBy int64
		Name, Email    string
	}
)

// The links between the fixtures. A product needs a merchant, so a call to
// s.Fixture[Product] also creates one. A referrer is optional.
var (
	productMerchant = fixture.NewLink(
		func(p *Product, m Merchant) { p.MerchantID = m.ID }, fixture.Required())
	customerReferrer = fixture.NewLink(
		func(c *Customer, ref Customer) { c.ReferredBy = ref.ID }, fixture.Role("referrer"))
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

// run creates the environment and runs the tests. It returns the exit code,
// so that its deferred cleanups run before [os.Exit].
func run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "showcase")
	if err != nil {
		return setupFailed(err)
	}
	defer os.RemoveAll(dir)

	db, err := sql.Open("sqlite", filepath.Join(dir, "shop.db"))
	if err != nil {
		return setupFailed(err)
	}
	defer db.Close()
	if _, err = db.Exec(showcase.Schema); err != nil {
		return setupFailed(err)
	}

	env, err = dokime.NewCustomEnvironment(
		// The factory builds the real application for each test.
		func(_ *testing.T, s *dokime.FactoryContext) *Session {
			smtpServer := mailenv.ServerFor(s, "mail")
			mailer := showcase.SMTPMailer{
				Addr:     smtpServer.Addr(), // The production address: "smtp.example.com:587".
				From:     "shop@example.com",
				Dial:     smtpServer.DialContext, // A connection to the fake SMTP server.
				TLS:      smtpServer.TLSConfig(), // STARTTLS with the certificate of the fake.
				Username: "shop",
				Password: "secret",
			}
			app := showcase.New(
				sqlstore.DB(s),                     // The database, inside the transaction of the test.
				httpenv.EgressClientFor(s),         // A client that sends HTTP calls to the fakes.
				mailer,                             // Mail goes to the fake SMTP server.
				slog.New(dokime.NewSlogHandler(s)), // Logs go to the test that caused them.
			)
			return &Session{App: httpenv.NewAppOf[*httpenv.DefaultRequest[*Resp], *Resp](s, app)}
		},
		sqlstore.WithDB(db,
			dokime.WithFixture(insertMerchant),
			dokime.WithFixture(insertProduct),
			dokime.WithFixture(insertCustomer),
		),
		dokime.WithLinks(productMerchant, customerReferrer),
		httpenv.WithUpstream("payments.example", paymentsFake(), dokime.WithName("payments")),
		mailenv.WithUpstream("mail",
			mailenv.SMTP("smtp.example.com:587", mailenv.RequireAuth("shop", "secret")),
		),
	)
	if err != nil {
		return setupFailed(err)
	}
	return m.Run()
}

func setupFailed(err error) int {
	fmt.Fprintln(os.Stderr, "setup:", err.Error())
	return 1
}

// TestCheckout checks the main path of an order and then 1 edge case. A
// referred customer orders products while the payments service has a short
// outage. Then 5 customers order the last item at the same time.
func TestCheckout(t *testing.T) {
	env.Run(t, func(s *Session) {
		// Small helpers for the checks below. Each takes the test and the
		// session, so the sub-test can use them too.
		stockOf := func(t *testing.T, s *Session, id int64) int64 {
			t.Helper()
			var stock int64
			row := s.DB().QueryRowContext(s.Context(),
				"SELECT stock FROM products WHERE id = ?", id,
			)
			if err := row.Scan(&stock); err != nil {
				t.Fatal(err)
			}
			return stock
		}
		// The service sends the receipt in the background, through SMTP.
		// Await waits for the mail. HTML returns the HTML part of the mail as
		// a *ReceiptBody.
		receiptOf := func(s *Session, c Customer) *ReceiptBody {
			return s.MailUpstream("mail").
				Await(mailenv.Recipient(c.Email), mailenv.Subject("Receipt for order *")).
				From("shop@example.com").
				HTML()
		}

		// 1 merchant has 3 products. Each product needs a merchant, so the
		// call creates 1 merchant for the 3 siblings. Into gives the test that
		// merchant. The third product is a limited item.
		var merchant Merchant
		products := s.FixtureN[Product](3,
			fixture.Into(&merchant),
			fixture.SetEach(func(p *Product, i int) {
				p.PriceCents = int64(500 * (i + 1))
				if i == 2 {
					p.Stock = 3
				}
			}),
		)
		limited := products[2]
		// Via fills the referrer link of alice with bob, so alice gets the
		// discount of a referred customer.
		bob := s.Fixture[Customer](fixture.Set(func(c *Customer) {
			c.Name = "bob"
		}))
		alice := s.Fixture[Customer](
			fixture.Set(func(c *Customer) {
				c.Name = "alice"
			}),
			fixture.Via(customerReferrer, bob),
		)

		// The payments service fails once. The service retries the charge.
		s.Egress().On("POST https://payments.example/v1/charges").Times(1).
			Respond(http.StatusServiceUnavailable, `{"error":"try again"}`)

		// The order of alice has 2 of the first product and 2 of the 3 limited
		// items: 40.00, minus the discount of 10%.
		key := "order-" + s.Rand().String(8)
		resp := s.App.POST("/orders").
			Header("Idempotency-Key", key).
			JSON(showcase.OrderRequest{
				CustomerID: alice.ID,
				Items: []showcase.Item{
					{ProductID: products[0].ID, Quantity: 2},
					{ProductID: limited.ID, Quantity: 2},
				},
			}).
			Expect().Paid(3600)

		// The calls and the SQL statements of this request only. The retry
		// sends the same charge, with the same idempotency key.
		charges := resp.Calls("POST /v1/charges").Count(2)
		for _, charge := range charges.All() {
			charge.Sent().
				JSON("amount_cents").Int(3600).
				JSON("destination").String(merchant.PayoutAccount).
				JSON("idempotency_key").String(key)
		}
		s.Store[*sql.DB]().SpanCalls(resp.Span(), "read products").Count(1) // No N+1 query.

		if stock := stockOf(t, s, limited.ID); stock != 1 {
			t.Errorf("limited stock = %d, want 1", stock)
		}
		receiptOf(s, alice).
			HTML("tr.item").Count(2).
			HTML("tr.item .product").Text(products[0].Name).
			HTML(".total").Text("36.00")

		// The edge case after the main path: 1 limited item stays in the stock.
		// 5 customers order the item at the same time.
		s.Run("the last item goes to only 1 of 5 customers", func(t *testing.T, s *Session) {
			buyers := s.FixtureN[Customer](5)

			codes := s.Concurrent(len(buyers), func(_ dokime.TestingT, s *Session, i int) int {
				return s.App.POST("/orders").
					Header("Idempotency-Key", "last-"+strconv.Itoa(i)).
					JSON(showcase.OrderRequest{
						CustomerID: buyers[i].ID,
						Items:      []showcase.Item{{ProductID: limited.ID, Quantity: 1}},
					}).
					Expect().Raw().StatusCode
			})
			// The service creates only 1 order. The other orders fail, because
			// the item is out of stock.
			created, conflict := http.StatusCreated, http.StatusConflict
			want := []int{created, conflict, conflict, conflict, conflict}
			if got := slices.Sorted(slices.Values(codes)); !slices.Equal(got, want) {
				t.Fatalf("status codes %v, want 1 Created and 4 Conflict", codes)
			}
			winner := slices.Index(codes, http.StatusCreated)

			// The sub-test sees only its own calls: 1 charge, not the 2 of
			// alice. The customers have no referrer, so the price is full.
			charge := s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(1).Last()
			charge.Sent().JSON("amount_cents").Int(limited.PriceCents)
			if stock := stockOf(t, s, limited.ID); stock != 0 {
				t.Errorf("limited stock = %d, want 0", stock)
			}
			receiptOf(s, buyers[winner]).
				HTML("tr.item").Count(1).
				HTML(".total").Text("15.00")
		})
	})
}

// random returns the seeded generator of the session in the context. The
// context of a fixture holds the session, so the fixtures below create the
// same values on every run.
func random(ctx context.Context) *dokime.Rand {
	s, _ := dokime.SessionFromContext(ctx)
	return dokime.CoreOf(s).Rand()
}

func insertMerchant(ctx context.Context, db *sql.DB, mod func(*Merchant)) (Merchant, error) {
	m := Merchant{Name: "merchant", PayoutAccount: "acct_" + random(ctx).String(10)}
	mod(&m)
	res, err := db.ExecContext(ctx,
		"INSERT INTO merchants (name, payout_account) VALUES (?, ?)", m.Name, m.PayoutAccount)
	if err != nil {
		return m, err
	}
	m.ID, err = res.LastInsertId()
	return m, err
}

func insertProduct(ctx context.Context, db *sql.DB, mod func(*Product)) (Product, error) {
	p := Product{Name: "product-" + random(ctx).String(4), PriceCents: 1000, Stock: 10}
	mod(&p) // The link sets MerchantID.
	res, err := db.ExecContext(ctx,
		"INSERT INTO products (merchant_id, name, price_cents, stock) VALUES (?, ?, ?, ?)",
		p.MerchantID, p.Name, p.PriceCents, p.Stock)
	if err != nil {
		return p, err
	}
	p.ID, err = res.LastInsertId()
	return p, err
}

func insertCustomer(ctx context.Context, db *sql.DB, mod func(*Customer)) (Customer, error) {
	c := Customer{Name: "customer", Email: "customer+" + random(ctx).String(6) + "@example.com"}
	mod(&c)
	referredBy := sql.NullInt64{Int64: c.ReferredBy, Valid: c.ReferredBy != 0}
	res, err := db.ExecContext(ctx,
		"INSERT INTO customers (name, email, referred_by) VALUES (?, ?, ?)", c.Name, c.Email, referredBy)
	if err != nil {
		return c, err
	}
	c.ID, err = res.LastInsertId()
	return c, err
}

func paymentsFake() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/charges", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "ch_1"})
	})
	return mux
}
