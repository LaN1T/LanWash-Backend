// Package domain повторяет модели и правила Android-приложения (ru.lanwash.domain).
// JSON-имена полей совпадают с Kotlin-моделями, поэтому снимок данных декодируется в них без адаптеров.
package domain

type Role string

const (
	RoleClient   Role = "CLIENT"
	RoleOwner    Role = "OWNER"
	RoleEmployee Role = "EMPLOYEE"
	RoleAdmin    Role = "ADMIN"
)

func (r Role) Valid() bool {
	switch r {
	case RoleClient, RoleOwner, RoleEmployee, RoleAdmin:
		return true
	}
	return false
}

type User struct {
	ID      string  `json:"id" db:"id"`
	Name    string  `json:"name" db:"name"`
	Phone   string  `json:"phone" db:"phone"`
	Role    Role    `json:"role" db:"role"`
	OwnerID *string `json:"ownerId" db:"owner_id"`
	WashID  *string `json:"washId" db:"wash_id"`
	TaxID   string  `json:"taxId" db:"tax_id"`
	Guest   bool    `json:"guest" db:"guest"`
}

// Owner возвращает id сети владельца: для владельца — его ownerId или собственный id.
func (u User) Owner() string {
	if u.OwnerID != nil && *u.OwnerID != "" {
		return *u.OwnerID
	}
	return u.ID
}

type Wash struct {
	ID           string  `json:"id" db:"id"`
	OwnerID      string  `json:"ownerId" db:"owner_id"`
	Name         string  `json:"name" db:"name"`
	Address      string  `json:"address" db:"address"`
	Latitude     float64 `json:"latitude" db:"latitude"`
	Longitude    float64 `json:"longitude" db:"longitude"`
	Posts        int     `json:"posts" db:"posts"`
	FreePosts    int     `json:"freePosts" db:"-"`
	Rating       float64 `json:"rating" db:"rating"`
	ReviewCount  int     `json:"reviewCount" db:"review_count"`
	DistanceKm   float64 `json:"distanceKm" db:"-"`
	Hours        string  `json:"hours" db:"hours"`
	ContactPhone string  `json:"contactPhone" db:"contact_phone"`
	Published    bool    `json:"published" db:"published"`
	Open         bool    `json:"open" db:"open"`
	LogoPath     *string `json:"logoPath" db:"logo_path"`
	Description  string  `json:"description" db:"description"`
	CoverPath    *string `json:"coverPath" db:"cover_path"`
}

type Review struct {
	ID        string `json:"id" db:"id"`
	WashID    string `json:"washId" db:"wash_id"`
	Author    string `json:"author" db:"author"`
	Rating    int    `json:"rating" db:"rating"`
	CreatedAt int64  `json:"createdAt" db:"created_at"`
	Text      string `json:"text" db:"text"`
	// UserID приходит только в собственном отзыве клиента: по нему приложение предлагает его изменить.
	UserID    *string `json:"userId" db:"user_id"`
	ReplyText string  `json:"replyText" db:"reply_text"`
	ReplyAt   *int64  `json:"replyAt" db:"reply_at"`
	ReplyBy   string  `json:"replyBy" db:"reply_by"`
}

type Service struct {
	ID              string `json:"id" db:"id"`
	WashID          string `json:"washId" db:"wash_id"`
	Name            string `json:"name" db:"name"`
	Description     string `json:"description" db:"description"`
	Price           int    `json:"price" db:"price"`
	DurationMinutes int    `json:"durationMinutes" db:"duration_minutes"`
	Extra           bool   `json:"extra" db:"extra"`
	Enabled         bool   `json:"enabled" db:"enabled"`
}

type Car struct {
	ID        string `json:"id" db:"id"`
	UserID    string `json:"userId" db:"user_id"`
	Brand     string `json:"brand" db:"brand"`
	Model     string `json:"model" db:"model"`
	Plate     string `json:"plate" db:"plate"`
	Region    string `json:"region" db:"region"`
	IsDefault bool   `json:"isDefault" db:"is_default"`
}

func (c Car) Title() string { return c.Brand + " " + c.Model }

type AppointmentStatus string

const (
	StatusExpected  AppointmentStatus = "EXPECTED"
	StatusCompleted AppointmentStatus = "COMPLETED"
	StatusCancelled AppointmentStatus = "CANCELLED"
)

// CancelReason — кто или что отменило запись. Пустая строка — записи, отменённые до появления причин.
type CancelReason string

const (
	CancelByClient CancelReason = "CLIENT"
	CancelByWash   CancelReason = "WASH"
	// CancelNoShow — клиент не заехал в бокс в течение NoShowMinutes после начала записи.
	CancelNoShow CancelReason = "NO_SHOW"
	// CancelExpired — ожидающая запись прошедшего дня.
	CancelExpired CancelReason = "EXPIRED"
)

// NoShowMinutes — опоздание, после которого запись без заезда в бокс отменяется.
const NoShowMinutes = 20

type BookedService struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Price int    `json:"price"`
}

type Appointment struct {
	ID                string            `json:"id" db:"id"`
	UserID            string            `json:"userId" db:"user_id"`
	WashID            string            `json:"washId" db:"wash_id"`
	CarID             string            `json:"carId" db:"car_id"`
	ServiceIDs        []string          `json:"serviceIds" db:"service_ids"`
	StartAt           int64             `json:"startAt" db:"start_at"`
	DurationMinutes   int               `json:"durationMinutes" db:"duration_minutes"`
	Total             int               `json:"total" db:"total"`
	BonusSpend        int               `json:"bonusSpend" db:"bonus_spend"`
	Cashback          int               `json:"cashback" db:"cashback"`
	Status            AppointmentStatus `json:"status" db:"status"`
	Post              int               `json:"post" db:"post"`
	CompletedAt       *int64            `json:"completedAt" db:"completed_at"`
	ServiceQuotes     []BookedService   `json:"serviceQuotes" db:"service_quotes"`
	CarTitle          string            `json:"carTitle" db:"car_title"`
	CarPlate          string            `json:"carPlate" db:"car_plate"`
	CarRegion         string            `json:"carRegion" db:"car_region"`
	SubscriptionID    *string           `json:"subscriptionId" db:"subscription_id"`
	LoyaltyRulesQuote *LoyaltyRules     `json:"loyaltyRulesQuote" db:"loyalty_rules_quote"`
	// ArrivedAt — когда сотрудник отметил заезд в бокс.
	ArrivedAt    *int64       `json:"arrivedAt" db:"arrived_at"`
	CancelReason CancelReason `json:"cancelReason" db:"cancel_reason"`
	// WalkIn — визит без записи: сотрудник провёл его по личному QR клиента.
	WalkIn bool `json:"walkIn" db:"walk_in"`
}

func (a Appointment) EndAt() int64 { return a.StartAt + int64(a.DurationMinutes)*60_000 }

type BonusLot struct {
	ID        string `json:"id" db:"id"`
	UserID    string `json:"userId" db:"user_id"`
	OwnerID   string `json:"ownerId" db:"owner_id"`
	Amount    int    `json:"amount" db:"amount"`
	Remaining int    `json:"remaining" db:"remaining"`
	ExpiresAt int64  `json:"expiresAt" db:"expires_at"`
	CreatedAt int64  `json:"createdAt" db:"created_at"`
}

type OperationType string

const (
	OpCashback OperationType = "CASHBACK"
	OpSpend    OperationType = "SPEND"
	OpExpired  OperationType = "EXPIRED"
	OpPayment  OperationType = "PAYMENT"
	OpTopUp    OperationType = "TOP_UP"
)

// Title повторяет OperationType.title из Kotlin; нужен для CSV.
func (t OperationType) Title() string {
	switch t {
	case OpCashback:
		return "Кешбэк"
	case OpSpend:
		return "Списание бонусов"
	case OpExpired:
		return "Срок истёк"
	case OpPayment:
		return "Оплата"
	case OpTopUp:
		return "Пополнение сессии"
	}
	return string(t)
}

type PaymentChannel string

const (
	ChannelUnknown      PaymentChannel = "UNKNOWN"
	ChannelApplication  PaymentChannel = "APPLICATION"
	ChannelTerminal     PaymentChannel = "TERMINAL"
	ChannelCashier      PaymentChannel = "CASHIER"
	ChannelCash         PaymentChannel = "CASH"
	ChannelCashierCard  PaymentChannel = "CASHIER_CARD"
	ChannelSubscription PaymentChannel = "SUBSCRIPTION"
	ChannelReceipt      PaymentChannel = "RECEIPT"
	ChannelSystem       PaymentChannel = "SYSTEM"
)

type WalletOperation struct {
	ID             string         `json:"id" db:"id"`
	UserID         string         `json:"userId" db:"user_id"`
	OwnerID        string         `json:"ownerId" db:"owner_id"`
	Type           OperationType  `json:"type" db:"type"`
	Amount         int            `json:"amount" db:"amount"`
	CreatedAt      int64          `json:"createdAt" db:"created_at"`
	Description    string         `json:"description" db:"description"`
	SourceID       string         `json:"sourceId" db:"source_id"`
	WashID         *string        `json:"washId" db:"wash_id"`
	ActorUserID    *string        `json:"actorUserId" db:"actor_user_id"`
	PaymentChannel PaymentChannel `json:"paymentChannel" db:"payment_channel"`
}

type LoyaltyRules struct {
	OwnerID         string `json:"ownerId" db:"owner_id"`
	CashbackPercent int    `json:"cashbackPercent" db:"cashback_percent"`
	MaxSpendPercent int    `json:"maxSpendPercent" db:"max_spend_percent"`
	ValidityDays    int    `json:"validityDays" db:"validity_days"`
	// SubscriptionPrice — для приложений до 1.4: цена первого действующего абонемента сети, 0 — абонементов нет.
	// Абонементы теперь настраиваются как SubscriptionPlan.
	SubscriptionPrice int `json:"subscriptionPrice" db:"subscription_price"`
}

// DefaultRules — значения по умолчанию из Kotlin-модели LoyaltyRules.
func DefaultRules(ownerID string) LoyaltyRules {
	return LoyaltyRules{OwnerID: ownerID, CashbackPercent: 10, MaxSpendPercent: 30, ValidityDays: 90}
}

type ApplicationStatus string

const (
	ApplicationPending  ApplicationStatus = "PENDING"
	ApplicationApproved ApplicationStatus = "APPROVED"
	ApplicationRejected ApplicationStatus = "REJECTED"
)

type WashApplicationService struct {
	Name            string `json:"name"`
	Price           int    `json:"price"`
	Description     string `json:"description"`
	Extra           bool   `json:"extra"`
	DurationMinutes int    `json:"durationMinutes"`
}

type WashApplication struct {
	ID              string                   `json:"id" db:"id"`
	ContactName     string                   `json:"contactName" db:"contact_name"`
	Phone           string                   `json:"phone" db:"phone"`
	ContactPhone    string                   `json:"contactPhone" db:"contact_phone"`
	WashName        string                   `json:"washName" db:"wash_name"`
	Address         string                   `json:"address" db:"address"`
	Posts           int                      `json:"posts" db:"posts"`
	Services        []WashApplicationService `json:"services" db:"services"`
	LogoPath        *string                  `json:"logoPath" db:"logo_path"`
	PhotoPaths      []string                 `json:"photoPaths" db:"photo_paths"`
	Status          ApplicationStatus        `json:"status" db:"status"`
	RejectionReason string                   `json:"rejectionReason" db:"rejection_reason"`
	CreatedAt       int64                    `json:"createdAt" db:"created_at"`
	Latitude        *float64                 `json:"latitude" db:"latitude"`
	Longitude       *float64                 `json:"longitude" db:"longitude"`
	WashID          *string                  `json:"washId" db:"wash_id"`
	ExistingOwnerID *string                  `json:"existingOwnerId" db:"existing_owner_id"`
	// TemporaryPassword больше не отдаётся ни в снимке, ни по ids: его выдаёт один раз ClaimCredentials.
	TemporaryPassword string  `json:"temporaryPassword" db:"temporary_password"`
	Description       string  `json:"description" db:"description"`
	CoverPath         *string `json:"coverPath" db:"cover_path"`
	// CredentialsReady — заявка одобрена для нового владельца, пароль ещё не выдан и не истёк.
	CredentialsReady bool `json:"credentialsReady" db:"-"`
	// Служебные поля для CredentialsReady, наружу не уходят.
	CredentialsExpiresAt *int64 `json:"-" db:"credentials_expires_at"`
	HasClaim             bool   `json:"-" db:"has_claim"`
	// ClaimToken приходит только в ответе на подачу заявки: по нему заявитель один раз получает пароль.
	ClaimToken string `json:"claimToken,omitempty" db:"-"`
}

// CredentialsTTL — сколько живёт невыданный временный пароль владельца после одобрения заявки.
const CredentialsTTL = 7 * DayMillis

type Complaint struct {
	ID          string `json:"id" db:"id"`
	WashID      string `json:"washId" db:"wash_id"`
	Title       string `json:"title" db:"title"`
	Description string `json:"description" db:"description"`
	CreatedAt   int64  `json:"createdAt" db:"created_at"`
	Resolved    bool   `json:"resolved" db:"resolved"`
}

type Employee struct {
	ID       string `json:"id" db:"id"`
	OwnerID  string `json:"ownerId" db:"owner_id"`
	WashID   string `json:"washId" db:"wash_id"`
	Name     string `json:"name" db:"name"`
	Position string `json:"position" db:"position"`
	Active   bool   `json:"active" db:"active"`
	Phone    string `json:"phone" db:"phone"`
	UserID   string `json:"userId" db:"user_id"`
	// TemporaryPassword видит только владелец, пока сотрудник не сменит пароль.
	TemporaryPassword string `json:"temporaryPassword" db:"temporary_password"`
}

type ReceiptClaim struct {
	ID         string  `json:"id" db:"id"`
	UserID     string  `json:"userId" db:"user_id"`
	WashID     string  `json:"washId" db:"wash_id"`
	Amount     int     `json:"amount" db:"amount"`
	CreatedAt  int64   `json:"createdAt" db:"created_at"`
	Approved   *bool   `json:"approved" db:"approved"`
	PhotoPath  *string `json:"photoPath" db:"photo_path"`
	ApprovedAt *int64  `json:"approvedAt" db:"approved_at"`
	Cashback   int     `json:"cashback" db:"cashback"`
}

type Subscription struct {
	ID              string  `json:"id" db:"id"`
	UserID          string  `json:"userId" db:"user_id"`
	OwnerID         string  `json:"ownerId" db:"owner_id"`
	Title           string  `json:"title" db:"title"`
	RemainingVisits int     `json:"remainingVisits" db:"remaining_visits"`
	ExpiresAt       int64   `json:"expiresAt" db:"expires_at"`
	PlanID          *string `json:"planId" db:"plan_id"`
	TotalVisits     int     `json:"totalVisits" db:"total_visits"`
	// MaxVisitTotal — абонемент покрывает одну основную услугу без дополнительных не дороже этой суммы.
	MaxVisitTotal int `json:"maxVisitTotal" db:"max_visit_total"`
}

// SubscriptionPlan — абонемент, который продаёт сеть: число моек, цена, срок и потолок стоимости мойки.
type SubscriptionPlan struct {
	ID            string `json:"id" db:"id"`
	OwnerID       string `json:"ownerId" db:"owner_id"`
	Title         string `json:"title" db:"title"`
	Visits        int    `json:"visits" db:"visits"`
	Price         int    `json:"price" db:"price"`
	ValidityDays  int    `json:"validityDays" db:"validity_days"`
	MaxVisitTotal int    `json:"maxVisitTotal" db:"max_visit_total"`
	Active        bool   `json:"active" db:"active"`
	CreatedAt     int64  `json:"createdAt" db:"created_at"`
}

// ValidatePlan — те же границы, что и в приложении.
func ValidatePlan(p SubscriptionPlan) error {
	switch {
	case Len(Trim(p.Title)) < 2 || Len(Trim(p.Title)) > 60 || HasControl(p.Title):
		return Invalid("Название абонемента — от 2 до 60 символов")
	case p.Visits < 1 || p.Visits > 100:
		return Invalid("Количество моек — от 1 до 100")
	case p.Price < 100 || p.Price > 100_000:
		return Invalid("Цена абонемента — от 100 до 100 000 ₽")
	case p.ValidityDays < 1 || p.ValidityDays > 365:
		return Invalid("Срок действия — от 1 до 365 дней")
	case p.MaxVisitTotal < 100 || p.MaxVisitTotal > 100_000:
		return Invalid("Стоимость одной мойки — от 100 до 100 000 ₽")
	}
	return nil
}

type NetworkPeriod string

const (
	NetworkTrial   NetworkPeriod = "TRIAL"
	NetworkMonth   NetworkPeriod = "MONTH"
	NetworkYear    NetworkPeriod = "YEAR"
	NetworkOneTime NetworkPeriod = "ONE_TIME"
)

type WashNetwork struct {
	ID            string        `json:"id" db:"id"`
	OwnerID       string        `json:"ownerId" db:"owner_id"`
	Name          string        `json:"name" db:"name"`
	Price         int           `json:"price" db:"price"`
	WashCount     int           `json:"washCount" db:"wash_count"`
	CreatedAt     int64         `json:"createdAt" db:"created_at"`
	Active        bool          `json:"active" db:"active"`
	ValidUntil    int64         `json:"validUntil" db:"valid_until"`
	BillingPeriod NetworkPeriod `json:"billingPeriod" db:"billing_period"`
}

func (n WashNetwork) ActiveAt(now int64) bool {
	return n.Active && (n.ValidUntil == 0 || n.ValidUntil > now)
}

type NetworkInvoice struct {
	ID        string        `json:"id" db:"id"`
	NetworkID string        `json:"networkId" db:"network_id"`
	OwnerID   string        `json:"ownerId" db:"owner_id"`
	Period    NetworkPeriod `json:"period" db:"period"`
	Amount    int           `json:"amount" db:"amount"`
	WashCount int           `json:"washCount" db:"wash_count"`
	Status    string        `json:"status" db:"status"`
	CreatedAt int64         `json:"createdAt" db:"created_at"`
	PaidAt    *int64        `json:"paidAt" db:"paid_at"`
}

// Snapshot — данные, видимые текущему пользователю. Совпадает с Kotlin AppSnapshot.
type Snapshot struct {
	Users            []User             `json:"users"`
	Washes           []Wash             `json:"washes"`
	Services         []Service          `json:"services"`
	Cars             []Car              `json:"cars"`
	Appointments     []Appointment      `json:"appointments"`
	BonusLots        []BonusLot         `json:"bonusLots"`
	Operations       []WalletOperation  `json:"operations"`
	Rules            []LoyaltyRules     `json:"rules"`
	WashApplications []WashApplication  `json:"washApplications"`
	Complaints       []Complaint        `json:"complaints"`
	Employees        []Employee         `json:"employees"`
	ReceiptClaims    []ReceiptClaim     `json:"receiptClaims"`
	Subscriptions    []Subscription     `json:"subscriptions"`
	Networks         []WashNetwork      `json:"networks"`
	Reviews          []Review           `json:"reviews"`
	Plans            []SubscriptionPlan `json:"subscriptionPlans"`
	CurrentUserID    *string            `json:"currentUserId"`
}

// NetworkPrice — месячный тариф: 1490 ₽ за первую мойку и 790 ₽ за каждую следующую.
func NetworkPrice(washCount int) int {
	if washCount < 1 {
		washCount = 1
	}
	return 1490 + 790*(washCount-1)
}

// NetworkInvoicePrice — месяц по месячному тарифу, год по цене десяти месяцев.
func NetworkInvoicePrice(washCount int, period NetworkPeriod) (int, error) {
	switch period {
	case NetworkMonth:
		return NetworkPrice(washCount), nil
	case NetworkYear:
		return NetworkPrice(washCount) * 10, nil
	default:
		return 0, Invalid("Выберите месячный или годовой период оплаты")
	}
}
