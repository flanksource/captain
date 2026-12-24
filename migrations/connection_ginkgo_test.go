package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("migration connection during PostgreSQL startup", func() {
	starting := &pgconn.PgError{Code: "57P03"}
	badPassword := &pgconn.PgError{Code: "28P01"}

	It("retries wrapped IPv6 and IPv4 startup errors and returns the reserved connection", func(ctx SpecContext) {
		ready := new(sql.Conn)
		attempts := 0
		conn, err := reserveMigrationConn(ctx, func(context.Context) (*sql.Conn, error) {
			attempts++
			if attempts == 1 {
				return nil, fmt.Errorf("failed to connect: %w", errors.Join(
					fmt.Errorf("[::1]:5432: %w", starting), fmt.Errorf("127.0.0.1:5432: %w", starting)))
			}
			return ready, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(conn).To(BeIdenticalTo(ready))
		Expect(attempts).To(Equal(2))
	}, SpecTimeout(5*time.Second))

	DescribeTable("returns permanent errors on the first attempt", func(failure error) {
		attempts := 0
		_, err := reserveMigrationConn(GinkgoT().Context(), func(context.Context) (*sql.Conn, error) {
			attempts++
			Expect(attempts).To(Equal(1))
			return nil, failure
		})
		Expect(err).To(MatchError(failure))
	},
		Entry("invalid password", badPassword),
		Entry("startup followed by invalid password", errors.Join(starting, badPassword)),
		Entry("untyped error", errors.New("SQLSTATE 57P03")),
	)

	It("interrupts the wait on cancellation and retains the PostgreSQL error", func() {
		ctx, cancel := context.WithCancel(GinkgoT().Context())
		defer cancel()
		_, err := reserveMigrationConn(ctx, func(context.Context) (*sql.Conn, error) {
			cancel()
			return nil, starting
		})
		Expect(err).To(MatchError(context.Canceled))
		Expect(err).To(MatchError(starting))
	})

	It("honors a shorter caller deadline before retrying", func(specCtx SpecContext) {
		ctx, cancel := context.WithTimeout(specCtx, 50*time.Millisecond)
		defer cancel()
		attempts := 0
		_, err := reserveMigrationConn(ctx, func(context.Context) (*sql.Conn, error) {
			attempts++
			return nil, starting
		})
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(err).To(MatchError(starting))
		Expect(attempts).To(Equal(1))
	}, SpecTimeout(2*time.Second))
})
