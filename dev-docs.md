# Dev Docs — «Дурак Онлайн» (Бэкенд)

Документация разработчика по запуску, конфигурации и разработке бэкенд-сервиса карточной игры «Дурак Онлайн».

---

## 1. Архитектура и структура проекта

Проект организован по принципам чистой слоистой архитектуры (Clean/Hexagonal Architecture):

```
.
├── cmd/
│   └── server/
│       └── main.go                       # Точка входа в приложение, инициализация зависимостей (wire-style),
│                                         # запуск тикера матчмейкинга, graceful shutdown
├── docs/                                 # Сгенерированные Swagger-спецификации (docs.go, swagger.json, swagger.yaml)
├── internal/
│   ├── config/
│   │   └── config.go                     # Загрузка переменных окружения (порты, БД, JWT, TTL, матчмейкинг, WebSocket)
│   ├── delivery/
│   │   ├── http/
│   │   │   ├── handler.go                # HTTP-хэндлеры (AuthHandler): регистрация, логин, сброс пароля, профиль
│   │   │   ├── router.go                 # Регистрация маршрутов Gin, /health, /api/v1/ws и Swagger UI
│   │   │   └── middleware/
│   │   │       └── auth.go               # Проверка Bearer JWT и сверка token_version (инвалидация сессий)
│   │   └── ws/
│   │       ├── hub.go                    # ConnectionHub: реестр WebSocket-соединений, heartbeat, рассылка событий
│   │       └── handler.go                # WS-endpoint: upgrade, JWT-аутентификация, роутинг команд search:start/cancel
│   ├── domain/
│   │   ├── models.go                     # Сущности (User, PasswordResetToken), DTO, ошибки и интерфейсы авторизации
│   │   └── match.go                      # Сущности Match/MatchPlayer, события, ошибки и интерфейсы
│   │                                     # (MatchmakingService, MatchRepository, ConnectionHub)
│   ├── notifier/
│   │   └── console.go                    # ConsoleResetLinkSender — печать ссылки сброса пароля в консоль
│   ├── repository/
│   │   └── postgres/
│   │       ├── db.go                     # Подключение к PostgreSQL и автосоздание схемы
│   │       │                             # (users, password_reset_tokens, matches, match_players)
│   │       ├── user/
│   │       │   └── repository.go         # Реализация UserRepository
│   │       ├── resettoken/
│   │       │   └── repository.go         # Реализация PasswordResetRepository
│   │       └── match/
│   │           ├── repository.go         # Реализация MatchRepository: транзакционное создание матча,
│   │           │                         # проверка «игрок не в матче», отмена зависших waiting_start
│   │           └── repository_test.go    # Интеграционный тест (требует TEST_DATABASE_URL)
│   └── service/
│       ├── auth.go                       # Бизнес-логика AuthService: регистрация, логин, сброс пароля, профиль
│       ├── matchmaking.go                # Движок матчмейкинга: очередь (бакеты по ставке), тикер,
│       │                                 # эластичное рейтинговое окно, жадная группировка
│       └── matchmaking_test.go           # Юнит-тесты TC-3.1–TC-3.3, формулы окна, совместимости, бенчмарк NFR-3
├── pkg/
│   ├── hasher/
│   │   └── hasher.go                     # Хэширование паролей bcrypt
│   └── token/
│       └── jwt.go                        # Генерация и валидация JWT
├── dev-docs.md                           # Настоящее руководство разработчика
├── docker-compose.yml                    # Запуск сервиса и базы данных PostgreSQL
└── Dockerfile                            # Multi-stage сборка Go-бинарника в минимальном Alpine
```

Поток зависимостей: `main.go` собирает всё вручную — репозитории → сервис → хэндлер → роутер. Сервис и репозитории зависят от интерфейсов из `internal/domain`, а не от конкретных реализаций.

---

## 2. Реализованный функционал (MVP Этап 1 + Матчмейкинг)

1. **Регистрация (`POST /api/v1/auth/register`)**:
   - Без авторизации;
   - Проверка уникальности e-mail и логина (409 при конфликте);
   - Хэширование пароля (`bcrypt`);
   - Начисление стартового капитала: **5000 кредитов** и **1200 рейтинга** (по SRS / PRD);
   - Автоматическая генерация JWT-токена (по умолчанию на 24 часа).
2. **Вход в аккаунт (`POST /api/v1/auth/login`)**:
   - Без авторизации;
   - Аутентификация по логину (`username`) и паролю;
   - Единая ошибка 401 «неверный логин или пароль» в обоих случаях (не раскрывает существование аккаунта);
   - Возвращает JWT-токен и данные пользователя.
3. **Запрос сброса пароля (`POST /api/v1/auth/forgot-password`)**:
   - Без авторизации;
   - Защита от перебора аккаунтов (*anti-enumeration*): возвращается одинаковый статус независимо от того, существует e-mail или нет;
   - Токен сброса (UUID) с временем жизни (TTL) 30 минут;
   - Вывод ссылки и токена через абстракцию `ResetLinkSender` в консоль.
4. **Подтверждение сброса пароля (`POST /api/v1/auth/reset-password`)**:
   - Без авторизации;
   - Проверка срока действия и однократности использования токена;
   - **Инвалидация всех активных сессий**: инкрементируется `token_version` пользователя, после чего старые токены на других девайсах становятся невалидными (401).
5. **Профиль игрока (`GET /api/v1/profile/me`)**:
   - Доступен строго по Bearer токену (`Authorization: Bearer <token>`);
   - Возвращает: `id`, `email`, `username`, `credits`, `rating`, `total_matches`, `wins`.
6. **Проверка здоровья (`GET /health`)**:
   - Без авторизации; возвращает `{"status": "ok"}` (для docker-compose / мониторинга).
7. **Интерактивная Swagger документация**:
   - UI доступен по адресу: `http://localhost:8080/swagger/index.html`.
8. **Матчмейкинг (поиск матча, FR-3.1–FR-3.3)**:
   - WebSocket-шлюз `GET /api/v1/ws?token=<JWT>` (валидация токена и `token_version` на upgrade) — единственная точка входа в матчмейкинг;
   - Команды клиента: `search:start` (`bet`, `players` — точное число игроков в матче: 2–4, по умолчанию 4), `search:cancel`, `ping`;
   - События сервера: `search_started`, `match_found`, `search_timeout`, `search_cancelled`, `search_rejected` (`already_searching` / `in_match` / `invalid_bet` / `invalid_players`), `pong`;
   - Эластичное рейтинговое окно: старт `±200`, `+50` каждые 60 сек ожидания, потолок `±700`;
   - Таймаут поиска 600 сек → `search_timeout`;
   - Очередь in-memory, разбита на бакеты по ставке (`bet`): подбираются только игроки с одинаковой ставкой, одинаковым запрошенным числом игроков и совместимым рейтингом;
   - Матч создаётся, как только набралась полная группа запрошенного размера;
   - При нахождении группы матч атомарно создаётся в PostgreSQL (`matches` + `match_players` со снапшотами рейтинга, статус `waiting_start`, `bank = bet × игроков`), игроки получают `match_found`;
   - Инварианты: нельзя встать в очередь дважды; нельзя искать, находясь в незавершённом матче; ставка валидируется против кредитов; при дисконнекте WS игрок автоматически выбывает из очереди; переподключение по тому же токену не создаёт дубля в очереди.
9. **Тесты**:
   - Юнит-тесты движка (`internal/service/matchmaking_test.go`): формула окна, TC-3.1–TC-3.3, инварианты очереди, состав матча — `go test ./internal/service/`;
   - Бенчмарк NFR-3: `go test ./internal/service/ -bench=BenchmarkTick1000Seekers -run='^$'`;
   - Интеграционные тесты (требуют PostgreSQL, см. переменную `TEST_DATABASE_URL`):
     ```bash
     TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/durak_db?sslmode=disable' go test ./...
     ```

---

## 3. Требования к окружению

Для работы с проектом потребуется:
- **Docker** и **Docker Compose** (рекомендуемый способ запуска);
- Или локально: **Go 1.22+** и установленный сервер **PostgreSQL 14+**.

---

## 4. Запуск проекта

### 4.1 Быстрый запуск через Docker Compose (Рекомендуется)

Из корня проекта запустите сборку и контейнеры в фоне:
```bash
docker compose up --build -d
```

Проверить статус контейнеров:
```bash
docker compose ps
```

Просмотр логов бэкенда (включая ссылки сброса пароля):
```bash
docker compose logs -f backend
```

Остановка контейнеров:
```bash
docker compose down
```

Если необходимо удалить сохраненные данные базы:
```bash
docker compose down -v
```

---

### 4.2 Локальный запуск без Docker

1. Убедитесь, что PostgreSQL запущен и создана БД (например `durak_db`).
2. Задайте переменные окружения (или используйте значения по умолчанию):
   ```bash
   export DATABASE_URL="postgres://postgres:postgres@localhost:5432/durak_db?sslmode=disable"
   export SERVER_PORT="8080"
   export JWT_SECRET="your-local-secret"
   ```
3. Запустите приложение:
   ```bash
   go run ./cmd/server/main.go
   ```

---

## 5. Генерация Swagger-документации

В коде хэндлеров и `main.go` расставлены декларативные аннотации `swaggo`.

### 5.1 Установка swag CLI (однократно)
```bash
go install github.com/swaggo/swag/cmd/swag@latest
```
*Убедитесь, что путь `$(go env GOPATH)/bin` добавлен в переменную окружения `PATH`.*

### 5.2 Перегенерация документации
Выполните команду из корня проекта:
```bash
swag init -g ./cmd/server/main.go -o ./docs --parseDependency --parseInternal
```

После перегенерации в каталоге `docs/` обновятся файлы `docs.go`, `swagger.json`, `swagger.yaml`.
При перезапуске сервера интерактивный Swagger UI будет доступен по адресу:
👉 **[http://localhost:8080/swagger/index.html](http://localhost:8080/swagger/index.html)**

---

## 6. Примеры работы с API (cURL / HTTP)

### 6.1 Регистрация
```bash
curl -X POST http://localhost:8080/api/v1/auth/register \
  -H "Content-Type: application/json" \
  -d '{
    "email": "player1@example.com",
    "username": "CardMaster",
    "password": "Password123"
  }'
```
**Ответ (201 Created):**
```json
{
  "token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
  "user": {
    "id": "c1f7b82e-9d22-4416-...",
    "email": "player1@example.com",
    "username": "CardMaster",
    "credits": 5000,
    "rating": 1200,
    "total_matches": 0,
    "wins": 0,
    "created_at": "...",
    "updated_at": "..."
  }
}
```

### 6.2 Вход в аккаунт
```bash
curl -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{
    "username": "CardMaster",
    "password": "Password123"
  }'
```
**Ответ (200 OK):** тот же формат, что у регистрации (`token` + `user`).

### 6.3 Получение своего профиля
```bash
curl -X GET http://localhost:8080/api/v1/profile/me \
  -H "Authorization: Bearer <ВСТАВЬТЕ_ВАШ_ТОКЕН>"
```
**Ответ (200 OK):**
```json
{
  "id": "c1f7b82e-9d22-4416-...",
  "email": "player1@example.com",
  "username": "CardMaster",
  "credits": 5000,
  "rating": 1200,
  "total_matches": 0,
  "wins": 0
}
```

### 6.4 Проверка здоровья сервиса
```bash
curl -X GET http://localhost:8080/health
```
**Ответ (200 OK):**
```json
{"status": "ok"}
```

### 6.5 Запрос сброса пароля
```bash
curl -X POST http://localhost:8080/api/v1/auth/forgot-password \
  -H "Content-Type: application/json" \
  -d '{
    "email": "player1@example.com"
  }'
```
В логах контейнера (`docker compose logs backend`) появится сообщение:
```
=======================================================
[PASSWORD RESET NOTIFICATION]
To: player1@example.com
Reset Token: 4945d8b2-5f72-4638-a89e-04f71a415a77
Reset Link:  http://localhost:8080/api/v1/auth/reset-password?token=4945d8b2-5f72-4638-a89e-04f71a415a77
Expires in:  30 minutes
=======================================================
```

### 6.6 Подтверждение смены пароля
```bash
curl -X POST http://localhost:8080/api/v1/auth/reset-password \
  -H "Content-Type: application/json" \
  -d '{
    "token": "4945d8b2-5f72-4638-a89e-04f71a415a77",
    "new_password": "NewSecretPassword123"
  }'
```
*После успешного сброса старый токен авторизации перестает действовать.*

---

## 7. Конфигурация через переменные окружения

| Переменная | По умолчанию | Описание |
|------------|--------------|----------|
| `SERVER_PORT` | `8080` | Порт HTTP сервера |
| `DATABASE_URL` | `postgres://postgres:postgres@localhost:5432/durak_db?sslmode=disable` | Строка подключения к PostgreSQL |
| `JWT_SECRET` | `super-secret-durak-jwt-key-2026` | Секретный ключ подписи JWT |
| `JWT_EXPIRATION_HOURS` | `24` | Срок жизни JWT токена в часах |
| `RESET_BASE_URL` | `http://localhost:8080/api/v1/auth/reset-password` | Базовый URL для генерации ссылки восстановления |
| `RESET_TOKEN_TTL_MINUTES` | `30` | Срок действия токена сброса пароля в минутах |
| `MM_BASE_WINDOW` | `200` | Базовое рейтинговое окно поиска (FR-3.1) |
| `MM_STEP` | `50` | Шаг расширения окна (FR-3.2) |
| `MM_STEP_EVERY_SEC` | `60` | Период расширения окна, сек (FR-3.2) |
| `MM_MAX_WINDOW` | `700` | Потолок рейтингового окна (FR-3.2) |
| `MM_TIMEOUT_SEC` | `600` | Таймаут поиска до `search_timeout` (FR-3.3) |
| `MM_TICK_MS` | `500` | Период тикера матчмейкера, мс |
| `MM_MIN_PLAYERS` | `2` | Минимально допустимое число игроков в матче |
| `MM_MAX_PLAYERS` | `4` | Максимально допустимое число игроков в матче (дефолт при `players=0`) |
| `WS_PING_SEC` | `30` | Интервал heartbeat (ping) WebSocket |
| `WS_WRITE_WAIT_SEC` | `10` | Дедлайн записи в WebSocket-соединение |

---

## 8. Архитектурные абстракции: интерфейс отправщика ссылок

В пакете `internal/domain/models.go` объявлен интерфейс:
```go
type ResetLinkSender interface {
    SendPasswordResetLink(ctx context.Context, email, token string) error
}
```
На этапе MVP используется `ConsoleResetLinkSender` (`internal/notifier/console.go`), который печатает ссылку в stdout.
Для подключения реальной почты (SMTP, Mailgun, SendGrid) достаточно создать структуру, реализующую данный интерфейс, и передать её в `NewAuthService` в `cmd/server/main.go` без изменений бизнес-логики.
