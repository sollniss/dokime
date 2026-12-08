// Package containers starts databases in containers for the TestMain of a
// test package. The package uses testcontainers-go, so it needs Docker or a
// compatible runtime:
//
//	func TestMain(m *testing.M) { os.Exit(run(m)) }
//
//	func run(m *testing.M) int {
//		pg, err := containers.Postgres(context.Background())
//		if err != nil {
//			fmt.Fprintln(os.Stderr, err)
//			return 1
//		}
//		defer pg.Stop()
//		db, err := sql.Open("postgres", pg.DSN)
//		...
//	}
//
// The package tries a failed start again, up to 4 times, because the start of
// a container sometimes fails on a loaded machine.
package containers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcmysql "github.com/testcontainers/testcontainers-go/modules/mysql"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	attempts    = 4
	portTimeout = 10 * time.Second
	// user is the user and the default name of each database. The constant
	// password is the password of the user.
	user     = "dokime"
	password = "dokime"
)

// Container is a database in a container.
type Container struct {
	// DSN is the data source name of the database for [database/sql].
	DSN string

	c testcontainers.Container
}

// Stop removes the container.
func (c *Container) Stop() error {
	return testcontainers.TerminateContainer(c.c)
}

// Option changes a container of [Postgres] or [MySQL].
type Option func(*config)

type config struct {
	image    string
	database string
}

// Image sets the image of the container, for example "postgres:16-alpine".
func Image(name string) Option { return func(c *config) { c.image = name } }

// Database sets the name of the database. The default is "dokime".
func Database(name string) Option { return func(c *config) { c.database = name } }

func apply(image string, opts []Option) config {
	c := config{image: image, database: "dokime"}
	for _, o := range opts {
		o(&c)
	}
	return c
}

// Postgres starts a Postgres server and returns it when it accepts
// connections. The default image is "postgres:17-alpine". The DSN turns off
// TLS.
func Postgres(ctx context.Context, opts ...Option) (*Container, error) {
	cfg := apply("postgres:17-alpine", opts)
	c, err := start("postgres", func() (*tcpostgres.PostgresContainer, error) {
		return tcpostgres.Run(ctx, cfg.image,
			tcpostgres.WithDatabase(cfg.database),
			tcpostgres.WithUsername(user),
			tcpostgres.WithPassword(password),
			// The strategies of tcpostgres.BasicWaitStrategies, with a short
			// wait for the port.
			testcontainers.WithAdditionalWaitStrategy(
				wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
				wait.ForListeningPort("5432/tcp").WithStartupTimeout(portTimeout),
			),
		)
	})
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("containers: postgres DSN: %w", err), testcontainers.TerminateContainer(c))
	}
	return &Container{DSN: dsn, c: c}, nil
}

// MySQL starts a MySQL server and returns it when it accepts connections. The
// default image is "mysql:8.0".
func MySQL(ctx context.Context, opts ...Option) (*Container, error) {
	cfg := apply("mysql:8.0", opts)
	c, err := start("mysql", func() (*tcmysql.MySQLContainer, error) {
		return tcmysql.Run(ctx, cfg.image,
			tcmysql.WithDatabase(cfg.database),
			tcmysql.WithUsername(user),
			tcmysql.WithPassword(password),
			testcontainers.WithAdditionalWaitStrategy(
				wait.ForListeningPort("3306/tcp").WithStartupTimeout(portTimeout),
			),
		)
	})
	if err != nil {
		return nil, err
	}
	dsn, err := c.ConnectionString(ctx)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("containers: mysql DSN: %w", err), testcontainers.TerminateContainer(c))
	}
	return &Container{DSN: dsn, c: c}, nil
}

// start calls run until run returns a container, at most attempts times. start
// removes the container of each failed attempt.
func start[C testcontainers.Container](name string, run func() (C, error)) (C, error) {
	var errs []error
	for attempt := 1; attempt <= attempts; attempt++ {
		c, err := run()
		if err == nil {
			return c, nil
		}
		errs = append(errs, fmt.Errorf("attempt %d: %w", attempt, err))
		if termErr := testcontainers.TerminateContainer(c); termErr != nil {
			errs = append(errs, termErr)
		}
		fmt.Fprintf(os.Stderr, "containers: %s, attempt %d of %d: %v\n", name, attempt, attempts, err)
	}
	var zero C
	return zero, fmt.Errorf("containers: start %s: %w", name, errors.Join(errs...))
}
