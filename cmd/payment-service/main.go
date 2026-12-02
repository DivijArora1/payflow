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
)

func main() {
	_ = godotenv.Load()
	port := getEnv("PORT", "6060")
	// port := getEnv("PORT", "6060")
	dbURL := getEnv("DATABASE_URL",
		"postgres://payflow:payflow@localhost:5432/payflow?sslmode=disable")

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

	// Routes. Method patterns like "GET /health" need Go 1.22 or newer.
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		status, code := "connected to the database successfully", http.StatusOK
		if err := pool.Ping(ctx); err != nil {
			status, code = "database unavailable", http.StatusServiceUnavailable
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
	})

	log.Printf("payflow listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, mux))
}

// getEnv returns the environment variable, or a default if it is not set.
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
