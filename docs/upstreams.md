# Upstreams

An upstream is a service that the application calls, for example a payment
service. If the application calls real upstreams, the test has 3 problems:

- The test is not deterministic, because the requests go to the real network.
- The test has no isolation, because the requests are outside the rolled back
  transaction.
- The test cannot run in a bubble, because the fake clock does not move while a
  goroutine waits on a real connection.

Register each upstream by name. All protocols share 1 namespace. 2 upstreams
with the same name cause an error. A test gets an upstream by its name and the
type of its handle:

```go
conn := s.Upstream[*grpc.ClientConn]("billing").Ref
```

All protocols write to 1 ordered call log. A failure message shows every call
of the application in order.

## HTTP

In the factory, give the application the HTTP client from `httpenv.EgressClientFor(s)`.
If the application creates its own client, set the transport with
[`WithGlobal`](sessions.md#process-global-values). Then register a fake
upstream for the host that the application calls:

<!-- MDSYNC:go from:examples/egress_test.go region:egress -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    // Give the application the HTTP client of dokime. This client
    // intercepts outbound requests.
    return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
  },
  httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
    dokime.WithName("payments")),
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

  s.HTTPUpstream("payments").Calls("POST /v1/charges").
    Count(1).
    Last().Status(http.StatusOK)
})
```

Use the production host. The application needs no test configuration. dokime
serves upstreams on an in-process network without sockets, so upstreams also
work in `env.RunInBubble`.

For an `https` URL, the connection uses TLS and HTTP/2, as with the default
transport of Go. The application gets `resp.TLS`. The fake handler gets
`r.TLS`. A WebSocket upgrade uses HTTP/1.1. [TLS](#tls) describes the
certificates.

The TLS handshake takes 1 to 2 milliseconds for each upstream. To answer
without TLS, add `httpenv.WithoutUpstreamTLS()`. If the application uses
HTTP/1.1 in production, add `httpenv.WithoutUpstreamHTTP2()`.

The context of a fake handler contains the session that sent the request. The
context contains no other value from the context of the application.

> **NOTE:** `httpenv.EgressClientFor(s)` and `s.App.Client()` are 2 different clients.
> The application sends its outbound requests with `httpenv.EgressClientFor(s)`. In a
> test body, `s.EgressClient()` returns the same client. dokime sends inbound
> requests with `s.App.Client()`. `WithTransportWrapper` wraps
> `s.App.Client()`.

## Assertions

`Calls(pattern)` returns the recorded calls that match `"METHOD target"`.
`METHOD` can be `*`. A path that ends with `*` matches as a prefix.

A query string in the pattern limits the pattern to calls with these query
parameters, for example `"GET /v1/search?q=shoes"`. The call can have more
parameters and more values. A key without `=`, as in `"?page"`, needs only the
key. The `On` methods of an upstream and of `s.Egress()` create rules with the
same patterns:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_assertions -->
```go
up := s.HTTPUpstream("payments")
up.Calls("POST /v1/charges").Count(1)
up.Calls("DELETE /v1/charges/*").None()

call := up.Calls("POST /v1/charges").Last() // The Last method returns a *DefaultResponse.
call.Status(http.StatusOK)
// Sent returns the request that the application sent.
sent := call.Sent().Header("Idempotency-Key", "order-1")
if sent.String() != `{"amount":100}` {
  t.Errorf("sent body = %q", sent.Body())
}
```

`Last()` and `At(i)` return a `*DefaultResponse`, as an inbound request does. So
assertions such as `Status` and `As` work on the call. After an assertion on the
set fails, the later assertions do nothing. A failure message shows the full
request and response. For the calls to all hosts, use `s.Egress().Calls(...)`.
To check each call, range over the iterator `All()`:
`for _, call := range up.Calls("POST /v1/charges").All() { ... }`.

`Sent()` returns the request that the application sent, with the headers at
the time of the call. The sent request has these methods:

- `Header`
- `ContentType`
- `Body`
- `As`
- `Check`

The assertions for the query and the form have the names of the builder
methods:

- `Query(key, values...)` checks that a query parameter has exactly these
  values, in this order. `FormField(key, values...)` does the same for a field
  of a URL-encoded form body.
- `QueryParams(map)` and `FormData(map)` check the whole query or the whole
  form: the same keys, each with exactly its values. The map types are the
  types of the builder methods.
- `URL()` returns the URL. `Form()` returns all fields of the form.

A pattern selects calls that contain a value. An assertion checks all values.
For `?tag=red&tag=sale`, the pattern `"?tag=red"` matches. The assertion
`Query("tag", "red")` fails for the same call.

A response of `s.App` also has `Sent()`. There, it returns the request that
dokime sent, with the changes of the hooks. For the assertions of a mixin on the
request body, define a type with `httpenv.SentRequestBase` and the mixin. For 1
call, use `httpenv.SentAs`:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_sent_as -->
```go
// The type of the sent request has the JSON assertions of jsonq.
type ChargeRequest struct {
  httpenv.SentRequestBase[*ChargeRequest]
  jsonq.JSONExt[*ChargeRequest]
}

call := s.HTTPUpstream("payments").Calls("POST /v1/charges").Last()
httpenv.SentAs[*ChargeRequest](call).
  Header("Idempotency-Key", "order-1").
  JSON("amount").Int(100)
```

For a response type of your own, create the environment with
`httpenv.NewWithResponse`. Then `s.HTTPUpstream`, `s.Egress`, and `s.Invoke`
return calls of that type. The assertions of the response mixins, for example
`jsonq.JSONExt`, then also apply to the responses of outbound calls:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_calls_as -->
```go
// SentReq is the type of the sent requests, with the JSON assertions of jsonq.
type SentReq struct {
  httpenv.SentRequestBase[*SentReq]
  jsonq.JSONExt[*SentReq]
}
type MyResp struct {
  httpenv.ResponseBase[*MyResp]
  // With SentRequestsAs, the Sent method returns *SentReq.
  httpenv.SentRequestsAs[*MyResp, *SentReq]

  jsonq.JSONExt[*MyResp]
}
// The recorded calls of this session have the type *MyResp.
type Session = httpenv.ResponseSession[*MyResp]

env, err := httpenv.NewWithResponse[*MyResp](
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
  },
  httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
    dokime.WithName("payments")),
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *Session) {
  s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

  s.HTTPUpstream("payments").Calls("POST /v1/charges").
    Count(1).
    Last().
    Status(http.StatusOK).
    JSON("id").String("ch_1"). // The response of the fake.
    Sent().
    JSON("amount").Int(100) // The request of the application.
})
```

`httpenv.SentRequestsAs[*MyResp, *SentReq]` gives the `Sent()` method of each
response the type `*SentReq`. A [custom session](custom-sessions.md) embeds
`httpenv.CallsAs[*MyResp]` next to `dokime.SessionBase`. `dokimex.Session` already embeds
`httpenv.CallsAs[*dokimex.Response]`.

### Calls in the background

`Calls` returns the calls that the application sent so far. The application
can send a call in the background, for example after the response. For such a
call, use the `Await` method of the upstream. `Await` waits up to 5 s, or the
timeout of `dokime.Timeout`. Then `Await` returns the newest call that matches, as
`Last()` does:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_await -->
```go
s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

// Await waits for the call and returns it, as Last does.
s.HTTPUpstream("payments").Await("POST /v1/charges").Status(http.StatusOK)
```

If no call matches, `Await` fails the test with the recorded calls.
`s.Egress().Await(pattern)` waits for a call to any host.

`AwaitAtLeast(pattern, n)` waits for `n` or more calls and returns them as
`Calls` does. Use it to wait for a retry, or for a call that failed in the
transport. Such a call has no response, so `Await` fails the test for it:

```go
calls := s.HTTPUpstream("hooks").AwaitAtLeast("POST /hook", 2).Count(2)
calls.Last().Status(http.StatusOK)
```

A `None()` right after a request is a snapshot. The application can still
send the call a short time later. To check that a call is never sent, use 1 of 2
methods:

- `Never(pattern, wait)` checks that no call matches during the time `wait`,
  as `assert.Never` of the testify library does. It fails at the first call
  that matches. Inside a bubble, the wait uses the fake clock, so it takes no
  real time.
- `NeverUntilEnd(pattern)` checks at the end of the session, after the
  cleanups of the factory. So `NeverUntilEnd` sees the calls up to the stop of
  the application. The check takes no time. In a sub-session,
  `NeverUntilEnd` checks at the end of the sub-session.

```go
s.HTTPUpstream("hooks").Never("POST /hook", 200*time.Millisecond)
s.HTTPUpstream("hooks").NeverUntilEnd("DELETE /hook")
```

## Calls of 1 request

`Calls` on an upstream returns the calls of the session. `Calls` on a response
returns only the calls of that request:

<!-- MDSYNC:go from:examples/egress_test.go region:span_request -->
```go
first := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
second := s.App.POST("/checkout").Expect().Status(http.StatusAccepted)

// Each request caused 1 charge. The session saw 2.
first.Calls("POST /v1/charges").Count(1)
second.Calls("POST /v1/charges").Count(1)
s.HTTPUpstream("payments").Calls("POST /v1/charges").Count(2)
```

Each request is a span. The request context holds the ID of the span. A call
with the request context, or with a context from the request context, belongs
to the request. `context.WithoutCancel(r.Context())` keeps the ID. A call with a
new context has no span, but the session records the call.

Spans also separate the calls of `Concurrent` workers. `resp.Span()` returns the
span. `Span.Recorded()` returns an iterator over the calls of every protocol.
For the RPCs of a span, use `grpcenv.SpanCalls(span, pattern)`. With
`WithoutSessionHeader`, a response has no span. `Calls` on such a response fails
the test.

If the application does not give the context of the request to its client or
its database, the calls have no span. Then the calls of the span miss these
calls. `None()` can then pass also if the request sent such a call. So dokime
counts the calls without a span that match and that ran during the request.

If these calls can change the result, `Count`, `AtMost`, and `None` fail. The
failure tells you the reason. Give the context to the call. You can also check
the calls of the session instead. dokime counts a call without a span only if
the request has no call of the same store, or no outbound call. An
application that gives the context to some calls sends the other calls
without it on purpose, for example in a detached goroutine.

## Rules

An egress rule sets the response for the outbound requests that match its
pattern. The rule overrides the registered upstream. dokime tries the newest
rule first, so a rule of the test body overrides a rule of `BeforeEach`:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_rule -->
```go
s.Egress().On("POST https://api.payments.example/v1/charges").
  Respond(http.StatusTooManyRequests, `{"error":"rate_limited"}`)

s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
```

A rule answers with 1 of these methods:

- `Respond(status, body)`
- `RespondJSON(status, v)`
- `Handle(h)`
- `ReturnError(err)`
- `Wrap(fn)`

To limit a rule to the next `n` requests that match, put `Times(n)` first. The
later requests go to the lower layers, as if the rule did not exist.

The `ReturnError` method of a rule returns a transport error, which a fake
`http.Handler` cannot return:

<!-- MDSYNC:go from:examples/egress_test.go region:egress_failure -->
```go
s.Egress().On("POST https://api.payments.example/v1/charges").
  ReturnError(io.ErrUnexpectedEOF)

s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
```

`Wrap` adds a step before the lower layers. Your function gets the request and
a `next` function, which answers as the lower layers do. So a fault does not
need its own copy of the fake:

<!-- MDSYNC:go from:examples/lifecycle_test.go region:egress_wrap -->
```go
// Decline lets the charges reach the fake, which still checks them. Then
// Decline changes the response of the fake to 402 Payment Required.
func (p *payments) Decline() {
  p.Owner.Egress().On("POST " + chargesURL).Wrap(
    func(r *http.Request, next httpenv.RoundTripFunc) (*http.Response, error) {
      resp, err := next(r)
      if err != nil {
        return nil, err
      }
      resp.StatusCode, resp.Status = http.StatusPaymentRequired, "402 Payment Required"
      return resp, nil
    },
  )
}
```

The `next` function calls the older rules. Your function works as an
`http.RoundTripper` does. If it reads the request body, it gives `next` a new
body, for example from `r.GetBody()`.

The request body of a call is the body of the application as it was read, as
a logging `RoundTripper` around the client of the application would see it.
Every reader counts: your function, the transport to the fake, or the egress
fallback. A body from `r.GetBody()` has the same bytes, so the call has the
longest part that a reader read. A body that your function puts in place of
the body of the application is not in the call. To check what the fake got,
assert in its handler.

A `Wrap` function or fallback owns the request body just like an
`http.RoundTripper`: it must forward the body or close it, even on error.
Close a body you ignore or replace; there is no need to drain it. You can
also read and close it after returning a response, even a `204 No Content`.
If you keep the body for an asynchronous upload, make sure cancellation can
stop it. Request-body assertions wait until a reader reaches EOF or all the
request bodies (including copies from `GetBody`) are closed or have returned
a read error. Leaving an unread body open can block those assertions.

The response is separate: `http.NoBody` is immediately available as an empty
record. For a streaming response, the record contains only what the application
reads. Closing the response early or canceling the request hangs up the stream;
dokime does not read the rest on the application's behalf.

## Network faults

Package `github.com/sollniss/dokime/netfault` adds network faults between the
application and a fake HTTP upstream. The package is in the root module. Enable
the faults for an upstream:

<!-- MDSYNC:go from:examples/netfault_test.go region:netfault_enable -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newPaymentsCallerHandler(httpenv.EgressClientFor(s))
  },
  httpenv.WithUpstream("api.payments.example", newPaymentsStub(),
    dokime.WithName("payments")),
  netfault.WithFaults("payments"),
)
```

Then add faults in the test:

<!-- MDSYNC:go from:examples/netfault_test.go region:netfault_reset -->
```go
payments := netfault.NetworkFor(s, "payments")
reset := payments.Add(netfault.ResetAfter(netfault.Downstream, 0))
s.App.POST("/checkout").Expect().Status(http.StatusBadGateway)
reset.Remove()

// 40ms in each direction, plus or minus 10ms.
payments.Add(netfault.Latency(40*time.Millisecond, 10*time.Millisecond))
start := time.Now()
s.App.POST("/checkout").Expect().Status(http.StatusAccepted)
// The time is the same on each run. Each direction adds at least 30ms.
if took := time.Since(start); took < 60*time.Millisecond {
  t.Errorf("checkout took %v, want at least 60ms", took)
}
```

The faults are:

- `Latency(delay, jitter)`, `Bandwidth(rate)`, and
  `Slicer(size, variation, delay)` change when the bytes arrive.
  `In(netfault.Downstream)` limits them to 1 direction. `Bandwidth` delivers
  the bytes in parts of about 1ms of transfer. So the first byte of a large
  write arrives after about 1ms, not after the whole write.
- `ResetAfter(dir, n)`, `CloseAfter(dir, n)`, and `BlackholeAfter(dir, n)` act
  after `n` more bytes in a direction. The application gets ECONNRESET, an
  early `io.EOF`, or no more bytes.
- `Down()` refuses each dial with ECONNREFUSED and resets the open connections.
- `On(selectors...)` limits a fault to some connections: `Nth(n)`,
  `FirstBytes(prefix)`, `Sometimes(p)`, or `Where(fn)`.

The faults are deterministic. The seed of the test sets the fault plan. In a
bubble, the times are exact on the fake clock. To try other fault plans, set a
new `DOKIME_SEED` in each CI run. If a test fails, the log shows the seed and
what the faults did.

Use the faults to test these behaviors of the application:

- Retries.
- Timeouts.
- Partial responses.
- Circuit breakers.

For example, `ResetAfter(netfault.Downstream, 0)` loses the response after the
request arrived. An unsafe retry then sends the POST 2 times.

For a fault at an offset inside a response, use HTTP/1.1 with
`WithoutUpstreamHTTP2`. HTTP/2 orders its frames differently on each run. With
TLS, the offsets count encrypted bytes. Without `WithDeterministicCrypto`, the
length of the handshake changes on each run.

For faults on a real TCP upstream, for example a database container, use
[`x/toxiproxy`](extensions.md#tcp-faults-githubcomsollnissdokimextoxiproxy). The faults of
`x/toxiproxy` are not deterministic.

## Unmatched requests

An outbound request that matches no rule and no upstream fails the test. The
failure message lists the registered upstreams. To send unmatched requests to a
transport, add `httpenv.WithEgressFallback(rt)`. With `http.DefaultTransport`,
the test has the 3 problems from the start of this page again.

## Sub-sessions

A sub-session sees only its own calls and the calls of its sub-sessions. The
parent sees all calls. A rule applies only to the session that added the rule
and to its sub-sessions. The same is true for the rules of a store. When a
sub-session ends, dokime removes its rules. All sessions of a test share 1
recorder, because the application gets its client only once, in the factory.

## WebSocket upstreams

`websocket.NewUpstream()` returns a fake WebSocket server. Register the server
as the handler of an HTTP upstream. In the test, the `Accept` method of the
server returns the connection that the application opened. The test reads
and sends messages on the connection:

<!-- MDSYNC:go from:examples/websocket_test.go region:websocket_upstream -->
```go
feed := websocket.NewUpstream()
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    return newFeedHandler(httpenv.EgressClientFor(s))
  },
  httpenv.WithUpstream("feed.example.com", feed, dokime.WithName("feed")),
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  s.App.POST("/subscribe").Expect().Status(http.StatusAccepted)

  // Accept returns the connection that the application opened.
  conn := feed.Accept(s)
  conn.Expect().Text("subscribe")
  conn.Send("100")
  s.Eventually(func() bool {
    return s.App.GET("/price").Expect().String() == "100"
  })
  conn.Close(websocket.StatusNormalClosure, "")

  s.HTTPUpstream("feed").Calls("GET /stream").Count(1)
})
```

Each connection is a call, so `Calls` counts the connections.
`HTTPCall.Transcript()` holds the bytes of a connection. `Upstream.Accept`
returns only the connections of the session that caused them. If a connection
stays open after the inbound request ends, use `context.WithoutCancel` for the
dial. A custom session that embeds `websocket.DialMixin` has `Accept` as a
method.

## Mail upstreams

Package `github.com/sollniss/dokime/x/mailenv` registers a fake mail server.
The application sends its mail as in production. The test checks the messages.
Rules of the test let the server reject messages. Register the server with a
transport, for example SMTP. Give the values of the server to the mail client of
the application:

<!-- MDSYNC:go from:examples/mail_test.go region:mail_upstream_env -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    // The mail client of the application dials the fake SMTP
    // server and trusts its certificate.
    srv := mailenv.ServerFor(s, "mailer")
    return newMailSignupHandler(smtpMailer{
      addr: srv.Addr(), // The production address.
      dial: srv.DialContext,
      tls:  srv.TLSConfig(),
    })
  },
  mailenv.WithUpstream("mailer",
    mailenv.SMTP("smtp.example.com:587", mailenv.RequireAuth("app", "secret")),
  ),
)
```

`srv.Addr()` returns the production address. `srv.DialContext` connects to the
fake on the in-process network, so the test also works in `env.RunInBubble`.
`srv.TLSConfig()` trusts the certificate of the fake, as [TLS](#tls) explains.
An application with its own mail interface can send through `srv.SendMail`,
which has the parameters of `net/smtp.SendMail` and a context.

`mailenv.SMTP` has these options:

| Option | Effect |
| --- | --- |
| `STARTTLS()` | The client starts TLS with STARTTLS. This option is the default. |
| `ImplicitTLS()` | The connection uses TLS from the first byte, as on port 465. |
| `PlainText()` | The server offers no TLS. |
| `RequireTLS()` | The server rejects a message before STARTTLS. |
| `RequireAuth(user, password)` | The server offers AUTH and rejects a message without AUTH and other credentials. Without this option, the server offers no AUTH. |
| `AllowInsecureAuth()` | The server offers AUTH also without TLS. `RequireAuth` with `PlainText()` needs this option. |
| `MaxSize(n)` | The server rejects a message of more than n bytes. |
| `Hostname(name)` | The server sends this name in the first reply. |
| `Timeout(d)` | The server waits this time for the client. The default is 5 minutes. |
| `ListenTCP()` | The server listens on a real TCP address. See [Clients without a dial function](#clients-without-a-dial-function). |

The SMTP server is part of the package `mailenv` and has no dependencies. So
the application can use any SMTP library in any version. A test usually does
not need the details of the server. They explain some replies:

- The server answers a command with a wrong form itself, for example
  `RCPT TO:bob` without angle brackets. Such a command is not in the messages
  of the upstream. An address with another error, for example a recipient
  without a domain, gets the reply 501 from the upstream and is in the
  messages.
- If the server rejected every recipient, it rejects DATA with 554 5.5.1. The
  attempt is in the messages after DATA, or when the client ends it with RSET,
  QUIT, or the end of the connection. Use `Await` for an attempt that ends
  with the end of the connection.
- The server offers AUTH only with `RequireAuth`, and only on a TLS
  connection, as a real submission server. AUTH without TLS gets 538 5.7.11.
  AUTH without `RequireAuth` gets 503 5.5.1.
- A reply with more than one line has the enhanced code on each line.
- After QUIT and after a 421 reply, the server closes the connection.
- The server sends the reply 421 to a client that sends nothing for the time
  of `Timeout`. Then the server closes the connection. In a bubble, this
  time is the fake time. So a test that lets 5 minutes pass finds a client
  that uses an idle connection again without a check.

The upstream converts the text of a message to UTF-8, for the charsets of
package `golang.org/x/net/html/charset`. The option
`mailenv.WithCharsetReader` of `mailenv.WithUpstream` replaces the function
that converts the text.

### Messages

Matchers select the messages. The `Await` method of the upstream waits until a
message matches:

<!-- MDSYNC:go from:examples/mail_test.go region:mail_upstream_test -->
```go
s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
  Expect().Status(http.StatusCreated)

// Await waits until a mail matches, also a mail that the application
// sends in the background.
mail := mailenv.UpstreamFor(s, "mailer").
  Await(mailenv.Recipient("bob@example.com"), mailenv.Subject("Confirm*"))
mail.From("no-reply@app.example").To("bob@example.com")

// HTML finds the elements of the HTML part with a CSS selector.
link, _ := mail.HTML("a").Text("Confirm").HTML("a").Get().Attr("href")
confirm, err := url.Parse(link)
if err != nil {
  t.Fatal(err)
}
s.App.GET(confirm.RequestURI()).Expect().Status(http.StatusOK)
```

The package has these matchers:

- `Recipient` selects by each address that gets the message: To, Cc, and
  Bcc.
- `From`, `To`, and `Cc` read the addresses of the header. `Bcc` selects
  by a recipient that is not in the header.
- `Subject` reads the subject.
- `Accepted` and `Rejected` read the answer of the server.
- `Where` takes a function of your own.
- `AllOf`, `AnyOf`, and `Not` combine matchers. The matchers of 1 call must
  all match.

In a matcher, `*` matches any text, as in `Recipient("*@example.com")`.
Addresses match without case. The assertions of a message, for example
`Subject`, compare exactly.

`Messages` returns all attempts of the application, also the attempts that the
server rejected. The `Accepted` and `Rejected` methods of the set return only
the accepted or only the rejected attempts. `mailenv.SpanMessages(resp.Span())`
returns the messages of 1 request.

A message has these assertions:

- `Subject(want)` checks the subject.
- `From`, `To`, `Cc`, and `Bcc` check the addresses, in any order.
- `Header(key, values...)` checks each other header, for example Reply-To.
- `Accepted()` and `Rejected()` check the answer of the server.
- `Text()` returns the text part, with `Equal`, `Contains`, and `Match`.
- `HTML(selector)` returns the elements of the HTML part, with the assertions
  of `x/htmlq`.
- `Attachments()` returns the attached files.

The `Match` method of a part takes a regular expression and returns its
matches, for example to read a token from the text:

```go
token := mail.Text().Match(`token=(\w+)`).First().Group(1)
```

`Attachments()` of a message returns a set of the attached files, as the
example below shows. The set has these methods:

- `Count`
- `At`
- `Named`
- `All`

An attached file has these methods:

- `Filename`
- `ContentType`
- `Content`
- `Size`
- The assertions of the text part.

```go
files := mail.Attachments().Count(2)
files.Named("report.csv").ContentType("text/csv").Contains("1,20")
```

For other data of a message, read its `Delivery` field. The field has these
values:

- The sender and the recipients of the transport.
- The answer to each recipient.
- The parsed message.

For a part type with mixins of your own, embed `mailenv.PartsAs` in the
message type, as the [showcase](../examples/showcase/showcase_test.go) does. A
custom session that embeds `mailenv.MailMixin` has `s.MailUpstream(name)` and
`s.Outbox()`.

### Rejected messages

A test of the application with a mail server that fails needs a rule. The
`On` method of the upstream adds a rule that rejects messages:

<!-- MDSYNC:go from:examples/mail_test.go region:mail_upstream_rule -->
```go
mailer := mailenv.UpstreamFor(s, "mailer")
mailer.On().Fail() // The mail server rejects each message.

s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
  Expect().Status(http.StatusBadGateway)

// The messages of the upstream include the rejected attempts.
mailer.Messages().Count(1).Last().Rejected().To("bob@example.com")
```

A rule answers with 1 of these methods:

- `Fail()` rejects the message with a permanent failure. A mail client does
  not send such a message again.
- `FailTemporarily()` rejects the message with a temporary failure. A mail
  client can send such a message again later.
- `Accept()` accepts the message. Use it in a sub-session to cancel a rule of
  the parent session.
- `Handle(fn)` decides with a function, for a test that needs a specific SMTP
  reply.

`Times(n)` limits the rule to the next n messages, for example for a test of a
retry. A rule of a sub-session ends with the sub-session. `netfault.WithFaults`
works on a mail upstream as on an HTTP upstream.

The server answers at once, as a real mail server does for a message that the
mail server does not take. A rule cannot return a mail later, after the server
took it. For such a test, send the notification of your mail provider directly
to the application, for example with `s.App.POST`.

The matchers of a rule decide when the rule applies:

- A rule with only `Recipient` matchers applies to each recipient. The server
  then rejects only that recipient. It accepts the other recipients.
- Every other rule applies to the complete message.

Every transport gives its messages to the server in these steps, also
`srv.SendMail`. So a rule gives the same answers and the same record for
every transport. At each step, the newest rule that selects the message gives
the answer. A rule does not change the answer of the other step. So a
rejected recipient stays rejected, also if a newer rule accepts the complete
message. Exclude a message from a rule with the matchers of that rule, for
example with `Not`.

### Clients without a dial function

Many mail libraries dial the address themselves, for example
`net/smtp.SendMail`. For such a client, the server listens on a real TCP
address with `ListenTCP`. The address of `SMTP` is then the listen address.
Port 0 gives each test a free port. `srv.Addr()` keeps the configured host, so
a client that checks the certificate for `localhost` works:

```go
mailenv.WithUpstream("mailer",
  mailenv.SMTP("localhost:0", mailenv.ListenTCP()),
)
```

Give the client `srv.Host()` and `srv.Port()`. A real connection does not work
in a bubble, so use `env.Run`.

The messages of a client that dials the address itself belong to the session,
but not to a span. A client that dials with `srv.DialContext` also gets a real
connection to this address. Its messages belong to the span of the dial. Such
a client usually checks the certificate with the default roots. Use
[`TrustTestCertificate`](#trust-in-the-whole-test-binary), or `PlainText()`.

## TLS

The TLS servers of dokime present a certificate for the host that the client
names. The servers are the fake HTTP upstreams, the application with
`WithTLS`, and the mail servers of `x/mailenv`. The test certificate of dokime
signs each certificate. A client that dials an IP address names no host and
gets a certificate for that IP address. The certificates are the same in each
run and are valid for the fake clock of a bubble.

The clients of dokime accept these certificates: `s.App.Client()` and
`httpenv.EgressClientFor(s)`. For another client of the application, use 1 of these
ways:

- `srv.TLSConfig()` of a mail upstream.
- `ext.TestCertPool()` as the `RootCAs` of your own `tls.Config`.
- `dokime.TrustTestCertificate` for a client that takes no configuration.

### Trust in the whole test binary

If the application builds its own TLS configuration, the client checks the
certificate with the default roots. `dokime.TrustTestCertificate` adds the
test certificate to the default roots of the test binary, for the hosts that
you give. Call it in `TestMain`, before the first TLS connection:

```go
func TestMain(m *testing.M) {
  if err := dokime.TrustTestCertificate("smtp.sendgrid.net"); err != nil {
    log.Fatal(err)
  }
  os.Exit(m.Run())
}
```

The key of the test certificate is public. So `TrustTestCertificate` limits
the trust:

- It works only in a binary that `go test` built. In another binary, it
  changes nothing and returns an error.
- The default roots accept the test certificate only for the hosts that you
  give, `localhost`, and the loopback addresses. A name also covers its
  subdomains. A host can also be an IP address. For each other host, the
  clients accept only their usual roots, so a test that connects to a real
  service keeps the protection of TLS. Name constraints in the certificate
  enforce the limit.
- The trust ends with the test binary. `TrustTestCertificate` writes no file
  and does not change the trust store of the system or the environment of
  child processes.

Give all hosts in the first call, because Go sets the default roots only once
in a process. A later call for hosts that the binary already trusts does
nothing, also for a subdomain of such a host. A later call with another host
returns an error. If another package set the fallback roots of
`crypto/x509` before, for example `golang.org/x/crypto/x509roots/fallback`,
`TrustTestCertificate` returns an error.

On Linux and the other Unix systems, the clients also trust the roots of the
system. On macOS and Windows, the clients trust only the test certificate. A
test on these systems that connects to a real TLS service then fails.

## Other protocols

Any protocol can be an upstream, for example a message queue.
A fake needs a small adapter with 3 parts:

- A handle for the application that records each call in a `dokime.Recorder`.
- An exchange type that implements `dokime.CallDescriber` for failure messages.
- A register function that calls `dokime.WithUpstream`. `dokime.WithMatcher`
  sets the pattern syntax of `Calls`.

This fake mailer records the mail of the application and does not send it:

<!-- MDSYNC:go from:examples/adapter_test.go region:adapter_mailer -->
```go
// Mailer is the handle that the application gets. In production, the
// application sends the mail through SMTP. In tests, it gets this fake handle.
type Mailer struct{ rec *dokime.Recorder }

// Send records the mail and does not send it.
func (m *Mailer) Send(to, subject string) error {
  m.rec.Record(dokime.Call{
    Op:       "send",
    Route:    to,
    Exchange: &mail{To: to, Subject: subject},
  })
  return nil
}

// mail is the exchange of 1 call. Failure messages use DescribeCall.
type mail struct{ To, Subject string }

func (m *mail) DescribeCall() string { return "mail to " + m.To + ": " + m.Subject }

// WithFakeMailer registers the fake mailer as an upstream. A pattern of
// Calls is a recipient address.
func WithFakeMailer(name string) dokime.EnvironmentOption {
  return dokime.WithUpstream(name,
    func(_ *testing.T, c *dokime.UpstreamContext) (*Mailer, error) {
      return &Mailer{rec: c.Recorder()}, nil
    },
    dokime.WithMatcher(func(to string) (dokime.CallMatcher, error) {
      return dokime.MatcherFunc(to, func(c *dokime.Call) bool {
        return c.Route == to
      }), nil
    }),
  )
}
```

The application gets the handle in the factory. The test checks the calls as
for any other upstream:

<!-- MDSYNC:go from:examples/adapter_test.go region:adapter_mailer_use -->
```go
env, err := httpenv.New(
  func(_ *testing.T, s *dokime.FactoryContext) http.Handler {
    // Give the application the handle of the upstream.
    return newSignupHandler(s.Upstream[*Mailer]("mail").Ref)
  },
  WithFakeMailer("mail"),
)
if err != nil {
  t.Fatal(err)
}

env.Run(t, func(s *httpenv.Session) {
  s.App.POST("/signup").JSON(map[string]string{"email": "bob@example.com"}).
    Expect().Status(http.StatusCreated)

  s.Upstream[*Mailer]("mail").Calls("bob@example.com").Count(1)
})
```

If the test expected 2 mails, the failure message lists the recorded calls:

```text
mail.Calls(bob@example.com): Count(2): assert: expected 2 matching outbound call(s), got 1
  recorded outbound calls:
    mail to bob@example.com: Welcome
```

> **NOTE:** `dokime.Recorder` has no `Fatal` method and no `FailNow` method,
> because an adapter records calls on the goroutines of the application.

For a package that supports a whole protocol, use
`github.com/sollniss/dokime/ext`, as `httpenv` and `x/grpcenv` do. The `ext`
package gives the parts of an environment, spans, and an in-process network
with the faults of `netfault`. For a complete adapter, see
`examples/internal/busfake`, a fake message bus that delivers messages
through `s.Invoke`.

### The root module and protocol packages

Package `dokime` has the API for tests and the shared types of protocol
packages and store adapters. Package `ext` has the API that only a protocol
package or a mixin needs. A test does not import `ext`.

A `dokime.Call` records 1 outbound request. The root module imports no
protocol package. So a `Call` holds only the data that every protocol has. A
`Call` keeps the rest in `Call.Exchange`. An adapter creates a view of a
`dokime.CallSet` with its own types and its own `CallMatcher` pattern syntax.
The view uses the `Chain`, the session filter, and the failure messages of the
`CallSet`.

On the server side, a protocol package resolves the session and the span of a
request with `ext.Attach`. Around the handler, `ext.StartHandlerRegion` marks
the handler in the [execution trace](traces.md#execution-traces).
`ext.LabelGoroutine` gives the goroutine of the handler the
[profiler labels](traces.md#profiler-labels) of the test that sent the
request.
