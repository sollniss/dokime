// Package fake adds deterministic fake data to dokime sessions. It uses
// gofakeit and seeds gofakeit from the random generator of the session.
//
// Embed [FakeMixin] in a session or in your own struct that embeds an App.
// The environment seeds [FakeMixin.Fake] from the Rand method of the session,
// so the same test always gets the same data. To get the data of a failed run
// again, run with the DOKIME_SEED value from the failure message.
//
// For code without a session, [New] returns a gofakeit.Faker for a
// [*testing.T].
package fake
