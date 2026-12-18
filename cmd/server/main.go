package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	_ "durak-online/docs"
	"durak-online/internal/config"
	deliveryHttp "durak-online/internal/delivery/http"
	"durak-online/internal/delivery/ws"
	"durak-online/internal/notifier"
	"durak-online/internal/repository/postgres"
	"durak-online/internal/repository/postgres/match"
	"durak-online/internal/repository/postgres/resettoken"
	"durak-online/internal/repository/postgres/user"
	"durak-online/internal/service"
	"durak-online/pkg/hasher"
	"durak-online/pkg/token"
)

// @title Durak Online Core API
// @version 1.0
// @description Бэкенд-сервис карточной игры «Дурак Онлайн» (MVP).
// @host localhost:8080
// @BasePath /
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Введите "Bearer <токен>" для авторизации.
func main() {
	cfg := config.LoadConfig()

	log.Printf("Connecting to database...")
	pg, err := postgres.NewDB(cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("Database connection error: %v", err)
	}
	defer pg.SQL.Close()
	log.Printf("Database connected and schema verified.")

	userRepo := user.NewRepository(pg.SQL)
	resetRepo := resettoken.NewRepository(pg.SQL)
	matchRepo := match.NewRepository(pg.SQL)
	bcryptHasher := hasher.NewBcryptHasher(10)
	jwtManager := token.NewJWTManager(cfg.JWTSecret, cfg.JWTExpiration)
	consoleSender := notifier.NewConsoleResetLinkSender(cfg.ResetBaseURL)

	authService := service.NewAuthService(
		userRepo,
		resetRepo,
		bcryptHasher,
		jwtManager,
		consoleSender,
		cfg.ResetTokenTTLMin,
	)

	hub := ws.NewHub(cfg.WSPingInterval, cfg.WSWriteWait)
	matchmakingService := service.NewMatchmakingService(matchRepo, userRepo, hub, cfg.MM)
	wsHandler := ws.NewHandler(hub, matchmakingService, authService, userRepo, cfg.WSPingInterval)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go matchmakingService.Run(ctx)

	authHandler := deliveryHttp.NewAuthHandler(authService)
	router := deliveryHttp.SetupRouter(authHandler, authService, userRepo, wsHandler)

	server := &http.Server{
		Addr:    ":" + cfg.ServerPort,
		Handler: router,
	}

	go func() {
		log.Printf("Starting Durak Online HTTP Server on port :%s", cfg.ServerPort)
		log.Printf("Swagger documentation available at http://localhost:%s/swagger/index.html", cfg.ServerPort)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("Shutting down...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP server shutdown error: %v", err)
	}
	hub.CloseAll()
}
