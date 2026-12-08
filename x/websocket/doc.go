// Package websocket is the WebSocket client of dokime tests. A test opens a
// connection to the application with [Dial], sends messages, and checks the
// messages that the application sends back:
//
//	req := s.App.GET("/ws")
//	ws := websocket.Dial(s, req)
//	ws.SendJSON(subscribe{Topic: "orders"})
//	ws.Expect().As(&ack)
//	ws.Close(websocket.StatusNormalClosure, "")
//
// [NewUpstream] is a fake WebSocket server for an upstream of the application.
//
// Inside a bubble, the connection is in memory. A wait for a message moves the
// fake clock. The client takes its random values from the seed of the session,
// so the test sends the same bytes on every run.
// The client does not negotiate compression. It rejects a message of more than
// 32 MiB.
package websocket
