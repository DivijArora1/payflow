package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/joho/godotenv"

	"payflow/internal/api"
	"payflow/internal/gateway"
	"payflow/internal/service"
	"payflow/internal/store"
)

func main() {
	// Load .env if it exists. Ignore the error: in Docker or production there
	// may be no .env file, and real environment variables are used instead.
	_ = godotenv.Load()

	port := getEnv("PORT", "6060")
	dbURL := getEnv("DATABASE_URL",
		"postgres://payflow:payflow@localhost:5435/payflow?sslmode=disable")

	// Connect to PostgreSQL and make sure it is reachable before starting.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		log.Fatalf("could not create db pool: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("could not reach database: %v", err)
	}
	log.Println("connected to database")

	// Build the layers, from the bottom up:
	//   database store + gateway  ->  service  ->  HTTP handlers
	paymentStore := store.New(pool)
	gw := gateway.NewMock() // swapped for the real Razorpay gateway in Week 4
	log.Println("using mock gateway")
	svc := service.New(paymentStore, gw)

	// Routes. Method patterns like "GET /health" need Go 1.22 or newer.
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		status, code := "ok", http.StatusOK
		if err := pool.Ping(ctx); err != nil {
			status, code = "database unavailable", http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
	})

	api.New(svc).Routes(mux) // POST /payments, GET /payments/{id}

	// ReadHeaderTimeout stops a slow or broken client from holding a connection open forever.
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	log.Printf("payflow listening on :%s", port)
	log.Fatal(srv.ListenAndServe())
}

// getEnv returns the environment variable, or a default if it is not set.
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
