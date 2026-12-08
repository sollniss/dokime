// This file holds the example regions that godocsync copies into the doc
// comments. To copy your changes, run godocsync -fix.

package websocket_test

import (
	"github.com/sollniss/dokime/httpenv"
	"github.com/sollniss/dokime/x/websocket"
)

// subscribe is the message type of the package example.
type subscribe struct {
	Topic string `json:"topic"`
}

func _() {
	s := &httpenv.Session{}
	var ack struct{}

	/* #example package */
	req := s.App.GET("/ws")
	ws := websocket.Dial(s, req)
	ws.SendJSON(subscribe{Topic: "orders"})
	ws.Expect().As(&ack)
	ws.Close(websocket.StatusNormalClosure, "")
	/* #endexample */
}
