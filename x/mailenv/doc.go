// Package mailenv registers fake mail upstreams. The application sends mails
// as in production. The test checks the messages and injects failures.
//
// Register an upstream with [WithUpstream] and a transport, for example
// [SMTP]. In the factory, give the mail client of the application the values
// of [ServerFor]: the address, [Server.DialContext], and [Server.TLSConfig].
// An application with its own mail interface can use [Server.SendMail]
// instead.
//
// In the test, select messages with matchers, for example [Recipient] and
// [Subject]:
//
//	msg := s.MailUpstream("mailer").Await(
//		mailenv.Recipient("alice@example.com"))
//	msg.Subject("Confirm your account")
//	link, _ := msg.HTML("a.confirm").Get().
//		Attr("href")
//
// [UpstreamOf.On] adds rules that reject senders, recipients, or messages.
// The messages of a session are the accepted and the rejected attempts.
package mailenv
