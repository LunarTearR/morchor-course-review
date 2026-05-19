# SKILL.md

Technical playbook for Claude Code working in this repository. Describes patterns to follow when generating or modifying code.

---

## 0. Make Commands (cheat sheet)

Everything runs in Docker. Daily dev uses the `dev` stack (hot reload).

```bash
# Dev stack — hot reload (preferred for development)
make dev                           # start dev stack (docker compose -f docker-compose.dev.yml up -d)
make dev-build                     # rebuild dev images + start
make dev-down                      # stop dev services
make dev-logs                      # tail logs; make dev-logs svc=backend
make dev-migrate-up                # apply migrations on dev stack
make dev-migrate-down              # roll back 1 migration on dev stack
make dev-seed-faculties            # seed faculties on dev stack

# Prod stack — compiled binaries
make up / down / restart / build
make logs                          # all services; make logs svc=api
make migrate-up / migrate-down     # prod migrations
make seed-faculties                # prod seed

# Shared
make migrate-create name=add_foo   # generate up/down SQL pair
make db-shell                      # psql into postgres container
make help                          # full target list

# Local-host (bypasses Docker — needs Go / Node installed natively)
make api-run / api-dev / api-build / api-tidy / api-lint
make fe-install / fe-dev / fe-build
```

`make dev` is the entry point for almost everything. Run it once, then issue `make dev-migrate-up` + `make dev-seed-faculties` on a clean DB.

---

## 1. Clean Architecture — Dependency Rule

```
domain  ←  usecase  ←  adapter  ←  infrastructure
```

- **`internal/domain/`** — zero external imports. Only stdlib.
- **`internal/usecase/`** — imports domain only. Never imports adapter or infrastructure.
- **`internal/adapter/`** — imports domain + usecase/port. Never imports infrastructure directly.
- **`cmd/main.go`** — wires all layers. DB open, Redis open, server start, migration run all live here directly.

Violation: `domain` importing `gin`, `pgx`, `redis`, or any adapter package = architecture breach.

---

## 2. Domain Layer Patterns

### Entities (current shapes)

```go
// internal/domain/entity/review.go
type Review struct {
    ID           int
    CourseID     int       // FK → courses.id
    UserID       *int      // nil = anonymous
    Rating       uint8     // 1–5 (whole) — frontend sends 0.5 increments as float, backend stores int*2? No — keep uint8, accept rounded
    Grade        string    // "" = not specified
    AcademicYear int       // Buddhist era, e.g. 2567
    Semester     int       // 1, 2, or 3
    Content      string
    Category     string
    Program      string
    Professor    string
    ReviewerName string
    IPHash       string    // sha256(ip:ua) — never raw PII
    IsHidden     bool
    CreatedAt    time.Time
}

// internal/domain/entity/course.go
type Course struct {
    ID           int
    CourseCode   string    // CMU code e.g. "204111"
    NameEN       string
    NameTH       string
    Credits      uint8
    FacultyID    int
    Description  string
    Prerequisite string    // free text — added migration 000005
    Faculty               Faculty
    AvgRating             float64
    ReviewCount           int
    AISummary             string  // cached LLM summary of reviews (migration 000007)
    AISummaryReviewCount  int     // review count when summary was generated (migration 000008)
    AISummaryLastReviewID int64   // max review.id included in the cached summary (migration 000008)
}

// internal/domain/entity/faculty.go
type Faculty struct {
    ID     int
    Code   string
    NameTH string
    NameEN string
}
```

### Value Objects

```go
// internal/domain/valueobject/rating.go
type Rating uint8

func NewRating(v uint8) (Rating, error) {
    if v < 1 || v > 5 {
        return 0, domainerrors.ErrInvalidRating
    }
    return Rating(v), nil
}
```

```go
// internal/domain/valueobject/review_status.go
type ReviewStatus string

const (
    StatusPending  ReviewStatus = "pending"
    StatusApproved ReviewStatus = "approved"
    StatusRejected ReviewStatus = "rejected"
    StatusFlagged  ReviewStatus = "flagged"
)
```

### Domain Errors

Sentinel errors in `internal/domain/errors/errors.go`. Match with `errors.Is`.

```go
var (
    ErrCourseNotFound  = errors.New("course not found")
    ErrFacultyNotFound = errors.New("faculty not found")
    ErrDuplicateCourse = errors.New("course already exists")
    ErrReviewNotFound  = errors.New("review not found")
    ErrDuplicateReview = errors.New("you have already reviewed this course for this term")
    ErrHoneypotTripped = errors.New("invalid submission")
    ErrRateLimited     = errors.New("too many submissions, please try again later")
    ErrContentTooShort = errors.New("review content is too short")
    ErrInvalidRating   = errors.New("rating must be between 1 and 5")
    ErrInvalidSemester = errors.New("semester must be 1, 2, or 3")
)
```

---

## 3. Repository Pattern

### Interfaces — defined in domain

```go
// internal/domain/repository/review_repository.go
type ReviewRepository interface {
    Create(ctx context.Context, r *entity.Review) (*entity.Review, error)
    ListByCourse(ctx context.Context, courseID int, opts ListOpts) ([]entity.Review, int, error)
    CountRecentByHash(ctx context.Context, ipHash string, since time.Time) (int, error)
    ListDistinctPrograms(ctx context.Context) ([]string, error)
    CountVisibleByCourse(ctx context.Context, courseID int) (int, error)
    AggregateInsightTags(ctx context.Context, courseID int) ([]entity.TagCount, error)
    CountByTagOverlap(ctx context.Context, courseID int, tags []string) (int, error)
    ListLatestForSummary(ctx context.Context, courseID int, limit int) ([]ReviewContent, error)
}

// ReviewContent — narrow (id, content) pair used by the AI summary pipeline.
type ReviewContent struct {
    ID      int64
    Content string
}

type ListOpts struct {
    Limit  int
    Offset int
}

// internal/domain/repository/course_repository.go
type CourseListOpts struct {
    Search    string
    Faculties []string  // empty = all
    Credits   int       // 0 = all
    Category  string    // filters via EXISTS on review.category
    Programs  []string  // filters via EXISTS on review.program = ANY(...)
    SortBy    string
    Limit     int
    Offset    int
}

type CourseRepository interface {
    Exists(ctx context.Context, id int) (bool, error)
    Create(ctx context.Context, c *entity.Course) (*entity.Course, error)
    List(ctx context.Context, opts CourseListOpts) ([]entity.Course, int, error)
    GetByID(ctx context.Context, id int) (*entity.Course, error)
    UpdateAISummary(ctx context.Context, id int, summary string, reviewCount int, lastReviewID int64) error
}

// internal/domain/repository/faculty_repository.go
type FacultyRepository interface {
    ListAll(ctx context.Context) ([]entity.Faculty, error)
}

// internal/domain/repository/review_embedding_repository.go
// Per-review vector storage + vector-similarity search across courses.
// Implemented on top of reviews.embedding BYTEA (migration 000009).
type ReviewEmbeddingRepository interface {
    UpsertForReview(ctx context.Context, reviewID int64, vec []float32) error
    DeleteByCourse(ctx context.Context, courseID int) error
    ListByCourse(ctx context.Context, courseID int) ([]ReviewEmbedding, error)
    SearchCourses(ctx context.Context, vec []float32, opts SearchOpts) ([]CourseScore, error)
}

// internal/domain/repository/embedding_queue_repository.go
// Coalesces embedding-rebuild work. PK on course_id + ON CONFLICT DO NOTHING
// means N back-to-back reviews on the same course → 1 row.
type EmbeddingQueueRepository interface {
    Enqueue(ctx context.Context, courseID int) error
    ClaimBatch(ctx context.Context, n int) ([]int, error)
    Ack(ctx context.Context, courseIDs []int) error
}
```

Rules:
- Accept and return domain entities, never raw DB rows or pgx types.
- `context.Context` as first arg always.
- Map pgx errors to domain errors in `mapPgError` / `mapCourseError`.
- `List` returns `([]entity.T, int, error)` — `int` is total count for pagination.

### Postgres implementation

```go
type coursePgRepo struct{ db *sql.DB }

func NewCourseRepo(db *sql.DB) repository.CourseRepository {
    return &coursePgRepo{db: db}
}
```

- Use `database/sql` with `_ "github.com/jackc/pgx/v5/stdlib"`.
- SQL strings as `const` inside functions. String concatenation only for ORDER BY and WHERE clauses shared between count + list queries.
- `mapPgError` translates pgx unique-violation (23505) / FK violation (23503) to domain errors.
- LIKE/ILIKE searches use `escapeLike()` to prevent injection: `strings.ReplaceAll` on `\`, `%`, `_`.
- Course search: `to_tsvector + plainto_tsquery` for full-text with ILIKE fallback (`%term%` = contains, not prefix).
- Course list/get SQL includes `c.prerequisite` column (added migration 000005).

### Redis cache adapter

```go
// internal/adapter/cache/redis_faculty.go (decorator pattern)
type CachedFacultyRepo struct {
    inner repository.FacultyRepository
    rdb   *redis.Client
    ttl   time.Duration
}
```

Decorates the Postgres faculty repo. Wire in `cmd/main.go`:

```go
facultyRepo := postgres.NewFacultyRepo(db)
facultyRepo = cache.NewCachedFacultyRepo(facultyRepo, rdb, 24*time.Hour)
```

Cache the rarely-changing faculty list. Don't cache courses or reviews — write-heavy + filtered queries.

---

## 4. Port Interfaces (usecase/port)

```go
// internal/usecase/port/review_port.go

type SpamInput struct {
    HoneypotValue string
    SubmitterHash string
    CourseID      int
    Content       string
}

type SpamChecker interface {
    Check(ctx context.Context, in SpamInput) error
}

type Actor interface {
    SubmitterHash() string
    UserID() *int   // nil if anonymous
}

// internal/usecase/port/summary_port.go
//
// SummaryGenerator — implemented by adapter/aisummary.GeminiClient.
// Use case (course.GenerateReviewSummaryUseCase) depends only on this port,
// not on the Gemini client directly.
type SummaryGenerator interface {
    Generate(ctx context.Context, prompt string) (string, error)
}

// internal/usecase/port/embedding_port.go
//
// EmbeddingGenerator — implemented by adapter/aiembed.GeminiEmbedClient.
// Two instances exist in cmd/main.go:
//   rawEmbedGen   — used by the offline EmbeddingWorker (review text, unique per row → no cache).
//   queryEmbedGen — wrapped by ai.EmbeddingService (LRU L1 + Redis L2 + canonical key)
//                   used by the live semantic-search path (repeated queries → cache wins).
type EmbeddingGenerator interface {
    Generate(ctx context.Context, text string) ([]float32, error)
}
```

Use cases depend on these interfaces, never on concrete adapters. Input structs carry all data — no HTTP primitives (`*gin.Context`, `*http.Request`) ever enter a use case.

---

## 5. Use Case Structure

One file, one struct, one `Execute` method.

```go
// internal/usecase/review/create_review.go
type CreateReviewUseCase struct {
    reviews repository.ReviewRepository
    courses repository.CourseRepository
    spam    port.SpamChecker
}

type CreateReviewInput struct {
    CourseID      int
    Actor         port.Actor
    Rating        uint8
    Grade         string
    AcademicYear  int
    Semester      int
    Content       string
    Category      string
    Program       string
    Professor     string
    ReviewerName  string
    HoneypotValue string
}

func (uc *CreateReviewUseCase) Execute(ctx context.Context, in CreateReviewInput) (*entity.Review, error) {
    // 1. spam pipeline (honeypot → rate-limit → content)
    // 2. course exists check
    // 3. validate rating and semester
    // 4. build entity and persist
}
```

```go
// internal/usecase/course/create_course.go
type CreateCourseInput struct {
    CourseCode   string
    NameTH       string
    NameEN       string
    Credits      uint8
    FacultyID    int
    Description  string
    Prerequisite string   // optional, "" = none
}
```

Business validation lives in the use case, not the handler.

---

## 6. Anti-Spam Pipeline

### SubmitterHash (actor middleware)

```go
h := sha256.New()
h.Write([]byte(ip + ":" + ua))
hash := hex.EncodeToString(h.Sum(nil))
```

Never log or persist raw IPs. Only the hash is stored in `reviews.ip_hash`.

### Pipeline order (fastest first)

```
1. Honeypot       — "website" JSON field must be empty
2. Rate limit     — CountRecentByHash(hash, since) >= threshold → ErrRateLimited
3. Content rules  — len(TrimSpace(content)) < MinLen → ErrContentTooShort
```

Each checker implements `port.SpamChecker`. Composed via `spamcheck.Pipeline` (slice of SpamChecker, short-circuits on first error).

Rate limit (3 reviews/IP hash/hour) is **currently commented out** in `cmd/main.go` — re-enable after seeding test data.

---

## 7. HTTP Handler Pattern

Handlers: parse → call use case → map error → write response.

```go
func (h *ReviewHandler) Create(c *gin.Context) {
    courseID, err := strconv.Atoi(c.Param("id"))
    if err != nil {
        c.JSON(http.StatusBadRequest, gin.H{"error": "invalid course id"})
        return
    }
    var body dto.CreateReviewRequest
    if err := c.ShouldBindJSON(&body); err != nil {
        c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
        return
    }
    out, err := h.create.Execute(c.Request.Context(), reviewuc.CreateReviewInput{...})
    if err != nil {
        respondError(c, err)
        return
    }
    c.JSON(http.StatusCreated, dto.ToReviewResponse(out))
}
```

`respondError` maps domain errors to HTTP status codes:
- `ErrCourseNotFound` → 404
- `ErrDuplicateReview` → 409
- `ErrRateLimited` → 429
- `ErrHoneypotTripped`, `ErrInvalidRating`, `ErrInvalidSemester`, `ErrContentTooShort` → 422
- anything else → 500 with generic message

### Route registration

```go
// internal/adapter/http/router.go
func Register(r *gin.Engine,
    reviewHandler   *handler.ReviewHandler,
    facultyHandler  *handler.FacultyHandler,
    courseHandler   *handler.CourseHandler,
    semanticHandler *handler.SemanticSearchHandler,
    seoHandler      *handler.SEOHandler,
    cors configs.CorsConfig,
) {
    r.Use(middleware.CORS(cfg), middleware.Recovery(), middleware.RequestID(), middleware.Actor())
    r.GET("/healthz", ...)

    // SEO — outside /api/v1
    r.GET("/robots.txt",  seoHandler.Robots)
    r.GET("/sitemap.xml", seoHandler.Sitemap)

    v1 := r.Group("/api/v1")
    v1.Use(middleware.RateLimit(200, time.Minute))

    v1.GET("/courses",                  courseHandler.List)
    v1.POST("/courses",                 courseHandler.Create)
    v1.GET("/courses/semantic-search",  semanticHandler.Search)
    v1.GET("/courses/:id",              courseHandler.Get)
    v1.GET("/courses/:id/insights",     courseHandler.Insights)
    v1.GET("/courses/:id/reviews",      reviewHandler.List)
    v1.POST("/courses/:id/reviews",     reviewHandler.Create)
    v1.GET("/faculties",                facultyHandler.List)
    v1.GET("/programs",                 reviewHandler.ListPrograms)
}
```

Adding a new handler: add it to `Register` signature, wire in `cmd/main.go`.

---

## 8. DTO vs Entity Rules

| Concern | Use |
|---------|-----|
| HTTP request/response bodies | DTO (`internal/adapter/http/dto/`) |
| Business logic / persistence | Entity (`internal/domain/entity/`) |
| Cross-layer transport inside app | Entity |

DTOs hold json/binding tags; entities never do. Conversion functions live in the DTO package.

```go
// internal/adapter/http/dto/review_dto.go
type CreateReviewRequest struct {
    Rating       uint8  `json:"rating"         binding:"required,min=1,max=5"`
    Grade        string `json:"grade"`
    AcademicYear int    `json:"academic_year"  binding:"required,min=2560"`
    Semester     int    `json:"semester"       binding:"required,min=1,max=3"`
    Content      string `json:"content"        binding:"required,min=10,max=2000"`
    Category     string `json:"category"       binding:"max=255"`
    Program      string `json:"program"        binding:"max=255"`
    Professor    string `json:"professor"      binding:"max=255"`
    ReviewerName string `json:"reviewer_name"  binding:"max=100"`
    Website      string `json:"website"`      // honeypot — must be empty
}

// internal/adapter/http/dto/course_dto.go
type CreateCourseRequest struct {
    CourseCode   string `json:"course_id"    binding:"required,max=20"`
    NameTH       string `json:"name_th"      binding:"required,max=255"`
    NameEN       string `json:"name_en"      binding:"required,max=255"`
    Credits      uint8  `json:"credits"      binding:"required,min=1,max=12"`
    FacultyID    int    `json:"faculty_id"   binding:"required,min=1"`
    Description  string `json:"description"`
    Prerequisite string `json:"prerequisite" binding:"max=500"`
}

type CourseResponse struct {
    ID           int          `json:"id"`
    CourseCode   string       `json:"course_id"`
    NameTH       string       `json:"name_th"`
    NameEN       string       `json:"name_en"`
    Credits      uint8        `json:"credits"`
    Description  string       `json:"description"`
    Prerequisite string       `json:"prerequisite"`
    Faculty      FacultyEmbed `json:"faculty"`
    AvgRating    float64      `json:"avg_rating"`
    ReviewCount  int          `json:"review_count"`
}
```

Faculty list endpoint returns `{"data": []FacultyResponse}`. The frontend `fetchFaculties` unwraps `.data` before returning to callers.

---

## 9. PostgreSQL Query Patterns

### Full-text search on courses

```sql
-- 1. tsquery for full-word matching
to_tsvector('simple', name_th || ' ' || name_en || ' ' || course_id)
  @@ plainto_tsquery('simple', $search)

-- 2. ILIKE fallback for substring matching (e.g. "111" in "204111")
course_id ILIKE $likeContains ESCAPE '\'   -- $likeContains = '%' + escaped + '%'
```

`escapeLike(s)` escapes `\`, `%`, `_`. `'simple'` config works for both Thai and ASCII without stemming.

### Category filter via EXISTS

Course has no category column. Filter by reviewer-assigned category:

```sql
AND ($category = '' OR EXISTS (
    SELECT 1 FROM reviews rv2
    WHERE rv2.course_id = c.id
      AND rv2.category = $category
      AND NOT rv2.is_hidden
))
```

### Program filter via EXISTS (multi-select)

Same shape as category, but multi-valued. Pass `pq.Array(programs)` as bound param:

```sql
AND (cardinality($programs::text[]) = 0 OR EXISTS (
    SELECT 1 FROM reviews rv3
    WHERE rv3.course_id = c.id
      AND rv3.program = ANY($programs::text[])
      AND NOT rv3.is_hidden
))
```

Handler parses comma-separated `?program=ภาคปกติ,นานาชาติ` → `[]string` → `repo.List(opts)`. Frontend uses `resolveCourseTypes()` to expand the synthetic "อื่นๆ" selection before sending; if the resolved list covers every known program, the param is omitted (no filter).

### Aggregates inline

```sql
COALESCE(AVG(rv.rating) FILTER (WHERE NOT rv.is_hidden), 0) AS avg_rating,
COUNT(rv.id) FILTER (WHERE NOT rv.is_hidden) AS review_count
```

`GROUP BY c.id, f.id` required when joining reviews.

---

## 10. Config Pattern (Viper)

`configs/config.go` uses Viper with explicit `BindEnv` for every key that lacks a default, because `AutomaticEnv` alone does not reliably resolve keys with no registered default.

```go
viper.BindEnv("DATABASE_URL")
viper.BindEnv("DATABASE_PRIVATE_URL")
viper.BindEnv("PGHOST")
viper.BindEnv("REDIS_URL")
```

DB connection resolved by `resolveDBURL()`:
1. `DATABASE_PRIVATE_URL` (Railway internal)
2. `DATABASE_URL` (standard)
3. Build from `PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`

---

## 11. React + TypeScript Patterns

### Routing

```tsx
// App.tsx
<DataRefreshProvider>
  <ReviewModalProvider>
    <Layout>
      <Routes>
        <Route path="/"             element={<HomePage />} />
        <Route path="/search"       element={<CourseListPage />} />
        <Route path="/discover"     element={<DiscoverPage />} />
        <Route path="/courses/new"  element={<CreateCoursePage />} />
        <Route path="/courses/:id"  element={<CourseDetailPage />} />
      </Routes>
    </Layout>
  </ReviewModalProvider>
</DataRefreshProvider>
```

No `/reviews/new` route — review submission is a global modal.
`/discover` powers the vibe-search results page; HomePage's vibe-search card navigates here via `navigate('/discover?q=…')`.

### DataRefreshContext

Version-counter pattern for cross-page cache invalidation.

```tsx
// context/DataRefreshContext.tsx
interface Ctx {
  coursesV: number
  reviewsV: number
  bump: (k: 'courses' | 'reviews') => void
}
```

Each page includes the relevant counter in its fetch effect deps:

```tsx
const { coursesV } = useDataRefresh()
useEffect(() => {
  fetchCourses({...}).then(setCourses)
}, [coursesV, /* other deps */])
```

After mutations, call `bump('courses')` (or `bump('reviews')`) to invalidate all subscribers. CreateCoursePage calls `bump('courses')` after success. ReviewModalContext calls both `bump('reviews')` and `bump('courses')` after successful review (stats change).

### ReviewModalContext

Global review modal. Pages call `useReviewModal().open(opts)` to launch.

```tsx
interface OpenOpts {
  courseId?: number
  onSuccess?: (review: Review, courseId: number) => void
}
```

CourseDetailPage uses `onSuccess` for optimistic prepend:

```tsx
const optimisticAddReview = useCallback((review: Review) => {
  setReviews(prev => [review, ...prev])
  setTotal(prev => prev + 1)
  setCourse(prev => prev ? {
    ...prev,
    avg_rating: (prev.avg_rating * prev.review_count + review.rating) / (prev.review_count + 1),
    review_count: prev.review_count + 1,
  } : prev)
}, [])

openReview({ courseId: course.id, onSuccess: optimisticAddReview })
```

Modal portals to `document.body`. ESC + backdrop close + scroll lock all wired in the provider.

### State + fetch pattern in pages

```tsx
const loadInitial = useCallback(async () => {
    setLoading(true); setError(null)
    try {
        const res = await fetchCourses({ ...apiFilters, limit: LIMIT, page: 1 })
        setCourses(res.data); setTotal(res.total); setOffset(res.data.length)
    } catch {
        setError('โหลดข้อมูลไม่สำเร็จ กรุณาลองใหม่')
    } finally {
        setLoading(false)
    }
}, [apiFilters])

useEffect(() => { loadInitial() }, [loadInitial, coursesV])
```

### API client rules

- All HTTP via `src/api/client.ts`. Never call `fetch` directly from components.
- Base path: `VITE_API_BASE_URL` env var (baked at Vite build time) falling back to `/api/v1`.
- Throws `ApiError` (not plain `Error`) on non-2xx.
- When backend returns `{data: T[]}` envelope, unwrap in the API module — callers receive concrete type. Examples: `fetchFaculties()`, `fetchPrograms()`.

### Synthetic "อื่นๆ" filter — resolveCourseTypes

The `ประเภทหลักสูตร` (course type) checkbox group includes a synthetic "อื่นๆ" option that does NOT correspond to a literal DB value. Helper in `pages/CourseListPage.tsx`:

```ts
const MAIN_PROGRAMS = ['ภาคปกติ', 'ภาคพิเศษ', 'นานาชาติ']
const OTHER_PROGRAM = 'อื่นๆ'

export function resolveCourseTypes(selected: string[], allCourseTypes: string[]): string[] {
  if (selected.length === 0) return []
  const hasOther = selected.includes(OTHER_PROGRAM)
  const mains = selected.filter(s => s !== OTHER_PROGRAM)
  if (!hasOther) return mains
  // main 3 + อื่นๆ → covers everything → drop filter
  if (MAIN_PROGRAMS.every(m => mains.includes(m))) return []
  const others = allCourseTypes.filter(p => !MAIN_PROGRAMS.includes(p))
  return Array.from(new Set([...mains, ...others]))
}
```

`allCourseTypes` comes from `fetchPrograms()` (mounted once via `useEffect`). The resolved list is joined into `apiFilters.program` (CSV); when `resolved.length === 0` while `selected.length > 0`, the API param is sent empty (= no filter).

### CourseFilterPanel + drawer pattern

```tsx
<CourseFilterPanel {...filterProps} variant="inline" open={true} />   // desktop
{createPortal(
  <CourseFilterPanel {...filterProps} variant="drawer" open={filterOpen} />,
  document.body
)}                                                                     // mobile
```

CSS hides whichever variant doesn't match viewport. Drawer (`variant="drawer"`) is body-portaled to avoid iOS Safari `position: fixed` issues with ancestor `overflow` rules.

```css
.filter-panel.is-inline { display: block; }
.filter-panel.is-drawer { display: none; }

@media (max-width: 1024px) {
  .filter-panel.is-inline { display: none; }
  .filter-panel.is-drawer {
    display: block; position: fixed;
    transform: translateX(-100%);
    transition: transform 0.28s ease;
    isolation: isolate;
  }
  .filter-panel.is-drawer.is-open { transform: translateX(0); }
}
```

### PawRating component (replaces the removed `Rating`)

Row of 5 Font-Awesome paws (4 toes + 1 pad). Old hearts-based `Rating.tsx` is gone — everywhere ratings render uses `PawRating`.

**Display mode** — fractional fingers per 0.25 bucket:

```ts
function fingersForFrac(frac: number): number {
  if (frac <= 0)    return 0
  if (frac <= 0.25) return 1
  if (frac <= 0.50) return 2
  if (frac <= 0.75) return 3
  return 4
}
// rating 4.3 → 4 full paws + 5th paw with 2 toes lit (pad on, since fingers ≥ 1).
```

Pad lights when paw has ≥ 1 toe lit. Lit fill = `--accent-rose`; empty = greyed via `color-mix(in oklab, var(--ink-4) 22%, transparent)`.

**Interactive mode** — pass `onChange` to enable. Whole-paw click only (no per-finger click input):

```tsx
<PawRating value={rating} onChange={setRating} size={32} />
```

Hover preview lights paws up to hovered index; click sets integer 1–`max`. `.pr-slot` gets `cursor: pointer` + 1.12× hover scale via `.paw-rating-row.is-input`.

### PawScatter component (decorative watermarks)

Used as section backgrounds (hero, top-rated, free-elective, faculty). Seeded `mulberry32` PRNG + rejection sampling for anti-overlap. Same seed → same layout across reloads.

```tsx
<section className="section section--pawed">
  <PawScatter count={2} seed={117} sizeMin={400} sizeMax={640} />
  <div className="shell">...</div>
</section>
```

Section needs `.section--pawed` (adds `position: relative; overflow: hidden` + raises `.shell` z-index). To regenerate layout: change `seed`. To resize: pass `sizeMin`/`sizeMax`. To space more: pass `spacing={0.6}` (default `0.55`).

### Styling

Class-based design system in `src/index.css`. Tokens in `:root` (light) and `[data-theme="dark"]`:
- `--bg`, `--bg-soft`, `--surface`, `--border`, `--border-strong`
- `--ink-1` to `--ink-4` (heading → tertiary text)
- `--brand`, `--brand-soft`, `--brand-tint`, `--brand-deep`, `--brand-ink` (lavender scale)
- `--accent-rose`, `--accent-amber`, `--accent-mint`, `--accent-blue` (chip/tag colors)
- `--shadow-sm`, `--shadow-md`, `--shadow-lg`
- `--r-sm` through `--r-pill` (radius scale)
- `--font-thai`, `--font-display`, `--font-mono`

Utility classes: `.btn`, `.btn-primary/-ghost/-soft`, `.tag`, `.chip`, `.card`, `.input`, `.field`, `.seg`, `.form-row`, `.form-row-3`, `.form-actions`, `.paw-rating-row` (+ `.is-input`), `.paw-scatter`, `.section--pawed`, `.review`, `.course-card`, `.search-hero`, `.filter-panel`, `.responsive-grid-2/-3`, plus responsive helpers (`.line-clamp-N`, `.truncate`, `.shell`, `.shell-narrow`).

Theme persistence: `Layout.tsx` toggles `data-theme="dark"` on `<html>` and writes to localStorage.

---

## 12. Extensibility Patterns

### Adding authentication

1. `Review.UserID *int` is already nullable — no schema change.
2. Add JWT parsing in `internal/adapter/http/middleware/actor.go`. Populate an `authenticatedActor` that returns non-nil `UserID()`.
3. `ActorFromContext(c)` always returns a non-nil `port.Actor` — use cases don't change.

### Adding new domains

Follow the layer sequence: entity → repository interface → usecase → postgres impl → handler + dto → wire in router + main.
Never skip layers. A handler calling a repository directly violates the architecture.

### Re-enabling rate limiter

Uncomment this line in `cmd/main.go`:

```go
spamcheck.NewRateLimitChecker(reviewRepo, 3, time.Hour),
```

### AI Review Summary (Gemini)

Adapter: `internal/adapter/aisummary/gemini.go` — `GeminiClient` implements `port.SummaryGenerator`. Plain `net/http` against `https://generativelanguage.googleapis.com/v1beta/models/{model}:generateContent?key={apiKey}`. Built-in retry (3 attempts, 1s/2s/4s backoff) on `429` / `5xx` / network errors. `400` / `403` short-circuit (not retryable).

Use case: `internal/usecase/course/generate_review_summary.go` — `GenerateReviewSummaryUseCase`. Pure: caller decides when to invoke; this code always produces a fresh summary.

```go
items, _ := reviews.ListLatestForSummary(ctx, courseID, MaxReviewsInPrompt /* 50 */)
totalCount, _ := reviews.CountVisibleByCourse(ctx, courseID)
prompt, lastReviewID := buildPrompt(items)   // smart-trim each to 400 runes
summary, _ := generator.Generate(ctx, prompt)
courses.UpdateAISummary(ctx, courseID, summary, totalCount, lastReviewID)
```

Trigger decision: `internal/usecase/review/create_review.go::maybeRegenerateSummary`. After `reviews.Create` succeeds, fire-and-forget goroutine w/ `context.Background()` runs:

```go
firstTime := course.AISummary == "" && count >= summaryFirstThreshold   // 5
batched   := count >= course.AISummaryReviewCount + summaryStepInterval // +5
if firstTime || batched { summary.Execute(ctx, courseID) }
```

`>=` (not `==`) so a concurrent 4→6 jump still triggers.

Smart-trim (`smartTrim` in same file): collapses whitespace via `unicode.IsSpace`, caps rune length, back-tracks to last sentence terminator (`.!?。！？\n`) inside the trailing 20% window (min 30 runes) to avoid cutting mid-clause; appends `…` if cut.

Config: `cfg.Gemini.APIKey`, `cfg.Gemini.Model` (default `gemini-3-flash-lite`), `cfg.Gemini.TimeoutSec`. Empty key → `summaryGen = nil` in `cmd/main.go`; all summary code paths no-op silently (one startup log).

Wiring in `cmd/main.go`:

```go
var summaryGen port.SummaryGenerator
if cfg.Gemini.APIKey != "" {
    summaryGen = aisummary.NewGeminiClient(aisummary.GeminiConfig{
        APIKey: cfg.Gemini.APIKey, Model: cfg.Gemini.Model,
        Timeout: time.Duration(cfg.Gemini.TimeoutSec) * time.Second,
    })
}
generateSummary := courseuc.NewGenerateReviewSummary(reviewRepo, courseRepo, summaryGen)
createReview := reviewuc.NewCreateReview(reviewRepo, courseRepo, spamPipeline).
    WithSummaryRegenerator(generateSummary)
```

Schema (migrations 000007 + 000008):

```sql
ALTER TABLE courses ADD COLUMN ai_summary                TEXT   NOT NULL DEFAULT '';
ALTER TABLE courses ADD COLUMN ai_summary_review_count   INT    NOT NULL DEFAULT 0;
ALTER TABLE courses ADD COLUMN ai_summary_last_review_id BIGINT NOT NULL DEFAULT 0;
```

`UpdateAISummary` is the single point of write — sets all three columns atomically so the next regen-decision sees a consistent snapshot.

DTO: `ai_summary` field added to `CourseResponse` + `ToCourseResponse`. The two count/id columns stay internal — never exposed via API.

Frontend rendering: `frontend/src/components/AISummaryCard.tsx` (lavender-gradient card w/ inline sparkle SVG). `CourseDetailPage.tsx` renders it above the reviews list when `course.review_count >= 5 && course.ai_summary` is truthy. `coursesV` bump after review submit refreshes the card automatically once Gemini finishes.

### Adding a course field (precedent: prerequisite migration 000005)

1. `make migrate-create name=add_course_X` — generate up/down SQL pair.
2. Add `ALTER TABLE courses ADD COLUMN X ...` to the `.up.sql`.
3. Add field to `entity/course.go`.
4. Update `course_pg_repo.go` Create/List/GetByID SQL + Scan signatures.
5. Add field to `usecase/course/create_course.go` `CreateCourseInput`.
6. Add to `dto/course_dto.go` `CreateCourseRequest` + `CourseResponse` + `ToCourseResponse`.
7. Add field to frontend `types/course.ts` Course + CreateCoursePayload.
8. Surface in `CreateCoursePage.tsx` form + `CourseDetailPage.tsx` display.

### Frontend: cross-page data invalidation

When adding a mutation that affects another page's data:

1. After the mutation succeeds, call `bump('courses')` or `bump('reviews')` from `useDataRefresh()`.
2. Subscribers (any page that includes the version counter in its fetch `useEffect` deps) automatically refetch.
3. For instant feedback on the same page, also do an optimistic local state update before the bump.

---

## 13. Semantic ("Vibe") Search

Goal: free-form Thai phrases → relevant courses. Pipeline never blocks a review insert and never re-embeds review text at request time.

### Components (all in `internal/`)

- `adapter/aiembed/gemini_embed.go` — `GeminiEmbedClient` implements `port.EmbeddingGenerator` against `https://generativelanguage.googleapis.com/v1beta/models/{model}:embedContent`. Model default: `gemini-embedding-001`, 768 dims.
- `ai/embedding_service.go` — `EmbeddingService` wraps an upstream `EmbeddingGenerator` with L1 LRU (`MemCapacity=2048`) + optional Redis L2 (`SharedCache`, 30-day TTL) + `QueryPreprocessor` for canonical keys. Cache key prefix: `emb:q:v1:<model>:<dims>:`.
- `ai/intent_router.go` — `IntentRouter` = `QueryPreprocessor + IntentClassifier + IntentMapper`. Returns `(intent, filterHints, normalizedQuery)` in microseconds. Classifies FILTER / KEYWORD / SEMANTIC.
- `adapter/intent/file_loader.go` — `LoadFromFile(path)` reads `configs/intent.json`. Missing file ≠ fatal; mapper degrades to no-op (router always returns SEMANTIC).
- `adapter/repository/postgres/review_embedding_repo.go` — `SearchCourses(ctx, vec, opts)` ranks via cosine/dot similarity over `reviews.embedding`.
- `adapter/repository/postgres/embedding_queue_repo.go` — PK on `course_id` + `ON CONFLICT DO NOTHING` collapses bursts; `ClaimBatch(n)` uses `FOR UPDATE SKIP LOCKED`.
- `adapter/worker/embedding_worker.go` — background goroutine. `Start()` ticks every `Interval` (default 20s), claims `BatchSize` (50), calls `RebuildCourseEmbeddings.Execute(courseID)` w/ `PerJobTimeout` (60s). `Stop(ctx)` joins on shutdown.
- `usecase/course/rebuild_course_embeddings.go` — re-embeds all visible reviews for a course via the **raw** embed client, writes via `UpsertForReview`.
- `usecase/course/semantic_search_courses.go` — entry point used by `SemanticSearchHandler`. `.WithRouter(intentRouter)` enables Stage A short-circuit.

### Wiring contract (cmd/main.go)

```go
if cfg.Gemini.APIKey != "" {
    rawEmbedGen = aiembed.NewGeminiEmbedClient(...)
    queryEmbedGen = ai.NewEmbeddingService(ai.EmbeddingServiceConfig{
        Upstream: rawEmbedGen, SharedCache: sharedCache,
        TTL: 30 * 24 * time.Hour, MemCapacity: 2048,
        KeyPrefix: "emb:q:v1:gemini-embedding-001:768:",
    })
}
intentMapper, _ := intent.LoadFromFile(cfg.Intent.ConfigPath)  // non-fatal on miss
intentRouter := ai.NewIntentRouter(ai.NewQueryPreprocessor(), ai.NewIntentClassifier(intentMapper), intentMapper)
semanticSearch := courseuc.NewSemanticSearchCourses(reviewEmbedRepo, courseRepo, queryEmbedGen, intentMapper).
    WithRouter(intentRouter)

rebuildCourseEmbed := courseuc.NewRebuildCourseEmbeddings(reviewEmbedRepo, rawEmbedGen)
embedWorker := worker.NewEmbeddingWorker(embeddingQueueRepo, rebuildCourseEmbed, worker.Config{
    Interval: 20 * time.Second, BatchSize: 50, PerJobTimeout: 60 * time.Second,
})

createReview := reviewuc.NewCreateReview(reviewRepo, courseRepo, spamPipeline).
    WithSummaryRegenerator(generateSummary).
    WithEmbedEnqueuer(embeddingQueueRepo)   // sub-ms sync enqueue on insert
```

`embedWorker.Start()` runs **after** router registration but **before** `srv.ListenAndServe()`. `embedWorker.Stop(ctx)` runs **before** `srv.Shutdown(ctx)` so in-flight rebuilds finish (or hit their PerJobTimeout) while HTTP keeps draining.

### Two embed clients — why both

| Client | Used by | Why no/yes cache |
|--------|---------|------------------|
| `rawEmbedGen` | `EmbeddingWorker` (writes) | Review text is unique per row → cache hits never happen → wrapper would be pure overhead |
| `queryEmbedGen` | live `/semantic-search` (reads) | Queries repeat across users → LRU + Redis collapse paid calls |

Don't swap them. Don't wrap the worker client.

### Disabled state

Empty `GEMINI_API_KEY` → both clients `nil` → handler returns empty result, worker still runs but `RebuildCourseEmbeddings` no-ops gracefully (check generator non-nil first).

---

## 14. Course Insights (Vibe Tags)

`reviews.insight_tags TEXT[]` (migration `000006`). Submission UI on `ReviewForm` lets reviewer pick predefined chips; values stored verbatim.

Two repo methods power the detail page:

```go
AggregateInsightTags(ctx, courseID) ([]TagCount, error)   // GROUP BY tag, COUNT(*), unnest
CountByTagOverlap(ctx, courseID, tags []string) (int, error)  // reviews containing ALL selected tags
```

`GET /api/v1/courses/:id/insights` returns both aggregate counts and a baseline `total`. Frontend `CourseInsightPanel` + `InsightCheckboxes` use the aggregates to render selectable chips and update overlap counts on selection.

---

## 15. SEO

### Backend

`internal/adapter/http/handler/seo_handler.go` registers on the root router (not `/api/v1`):

- `GET /robots.txt` — `User-agent: *`, `Disallow: /api/`, `Sitemap: <base>/sitemap.xml`. `Cache-Control: public, max-age=86400`.
- `GET /sitemap.xml` — `courses.List(CourseListOpts{Limit: 5000, SortBy: "code"})` → urlset XML w/ static routes + `<base>/courses/<id>` per row. `Cache-Control: public, max-age=3600`.

Base URL resolution: `cfg.App.PublicBaseURL` (`APP_PUBLIC_BASE_URL`) → `X-Forwarded-Proto://X-Forwarded-Host` → empty. Always set `APP_PUBLIC_BASE_URL` in prod.

### Frontend

`frontend/index.html` is the crawler entry point — bots that don't execute JS only see this file:

- `<title>`, `<meta description>`, `<meta keywords>`, `<link rel="canonical">`.
- OG (`og:site_name`, `og:type=website`, `og:locale=th_TH`, `og:title`, `og:description`, `og:url`).
- Twitter Card.
- Inline `<script type="application/ld+json">` — `WebSite` w/ `alternateName` + `SearchAction`, `Organization` w/ logo.

`frontend/src/components/SEO.tsx`:

```ts
<SEO
  type="website" | "article"   // default 'article'
  title="…" description="…"
  canonical={`${siteOrigin()}/path`}
  image="…"
  jsonLd={ /* object | object[] */ }
/>
```

`useEffect` writes `<title>` + `meta[name|property]` + `link[rel=canonical]` + `<script id="seo-jsonld">`. Cleanup restores prev title and removes the script on unmount. `siteOrigin()` reads `VITE_PUBLIC_BASE_URL` env (Vite static replacement at build) and falls back to `window.location.origin`.

Pattern for content pages:

```tsx
<SEO
  type="article"
  title={`รีวิว ${course.course_id} ${course.name_th} (${course.faculty.name_th}) | morchorCourseReview`}
  description={course.description.slice(0, 160)}
  canonical={`${siteOrigin()}/courses/${course.id}`}
  jsonLd={buildCourseJsonLd(course, reviews, `${siteOrigin()}/courses/${course.id}`)}
/>
<noscript>
  <div style={{ position: 'absolute', left: -9999, top: -9999, width: 1, height: 1, overflow: 'hidden' }}>
    <h1>…</h1>
    {/* review excerpts, brand text, keywords */}
  </div>
</noscript>
```

`<noscript>` is offscreen so it never affects layout but is still in the DOM for crawlers.

### Crawler rendering (Prerender.io)

Vercel (`vercel.json`) uses a `has: [{type:"header", key:"user-agent", value:".*(Googlebot|…)"}]` matcher to rewrite `/courses/:id(\\d+)` → `https://service.prerender.io/https://morchorcoursereview.com/courses/:id`. Prerender returns a fully-rendered HTML snapshot to bots. Real users hit the SPA normally.

Prod-stack nginx mirrors this via `map $http_user_agent $is_seo_bot` + `location ~ ^/courses/[0-9]+$` with `proxy_pass https://service.prerender.io/$scheme://$host$request_uri`. Token placeholder lives in `nginx.conf` (`YOUR_PRERENDER_TOKEN`) — Vercel route uses the public endpoint without a token, but rate limits apply.

Both stacks also proxy `/sitemap.xml` + `/robots.txt` to the backend so they're served from the same origin as the frontend (`<base>/sitemap.xml` resolves against `morchorcoursereview.com`, not the Railway hostname).

### Required manual steps after deploy

Google Search Console → add property `morchorcoursereview.com` → verify (DNS TXT) → Sitemaps tab → submit `sitemap.xml` → URL Inspection → request indexing on homepage + a handful of course URLs. Then Bing Webmaster Tools, same flow. SEO tags alone don't trigger indexing — submission is required. First indexing takes 3–14 days.
