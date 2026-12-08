// Package selfserve is an application that opens its own database and serves
// HTTP itself, as the main package of many services does. Its tests show
// sqlstore.RegisterDriver, httpenv.ServerAt, and EnvironmentOf.With.
package selfserve

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/sollniss/dokime/examples/tour/userapi"
)

// Config is the configuration of the application.
type Config struct {
	// Addr is the address of the HTTP server.
	Addr string
	// DBDriver and DSN are the arguments of [sql.Open].
	DBDriver string
	DSN      string
	// Signups allows "POST /users". Without it, the request gets 403
	// Forbidden.
	Signups bool
}

// Server is the application that runs.
type Server struct {
	srv  *http.Server
	db   *sql.DB
	done chan struct{}
}

// Start opens the database and starts the HTTP server.
func Start(cfg Config) (*Server, error) {
	db, err := sql.Open(cfg.DBDriver, cfg.DSN)
	if err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", cfg.Addr)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	users := userapi.New(db, http.DefaultClient)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /users", func(w http.ResponseWriter, r *http.Request) {
		if !cfg.Signups {
			http.Error(w, "signups are closed", http.StatusForbidden)
			return
		}
		users.ServeHTTP(w, r)
	})
	mux.Handle("/", users)
	s := &Server{
		srv:  &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second},
		db:   db,
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		if serveErr := s.srv.Serve(l); !errors.Is(serveErr, http.ErrServerClosed) {
			panic(serveErr)
		}
	}()
	return s, nil
}

// Stop stops the HTTP server and closes the database.
func (s *Server) Stop() {
	_ = s.srv.Close()
	<-s.done
	_ = s.db.Close()
}
