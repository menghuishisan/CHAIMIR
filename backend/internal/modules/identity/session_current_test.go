// identity session_current_test 验证会话列表标出发起本次请求的会话,其余会话不标。
package identity

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/config"
	"chaimir/internal/platform/pgtypex"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/upload"
	"chaimir/pkg/crypto"

	"github.com/gin-gonic/gin"
	"github.com/xuri/excelize/v2"
)

func TestAccountFilterBounds(t *testing.T) {
	for _, tc := range []struct {
		query  string
		status int16
		valid  bool
	}{
		{"", 0, true}, {"status=4&role=2&page=2&size=10", AccountStatusArchived, true},
		{"status=5&role=2&page=2&size=10", 0, false}, {"status=6", 0, false}, {"role=3", 0, false},
		{"status=-1", 0, false}, {"role=65537", 0, false}, {"page=-1", 0, false}, {"size=9223372036854775808", 0, false},
	} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/accounts?"+tc.query, nil)
		q, ok := bindAccountQuery(c)
		if ok != tc.valid || !ok && recorder.Body.Len() == 0 {
			t.Fatalf("account filters %q valid=%v body=%q", tc.query, ok, recorder.Body.String())
		}
		if ok && tc.query != "" && (q.Status != tc.status || q.BaseIdentity != BaseIdentityTeacher || q.Page != 2 || q.Size != 10) {
			t.Fatalf("filters lost: %+v", q)
		}
	}
}

func TestImportTemplateDownloads(t *testing.T) {
	router := gin.New()
	router.GET("/accounts/import/template", accountAPI{}.importTemplate)
	router.GET("/org/import/template", orgAPI{}.importOrgTemplate)
	for _, tc := range []struct {
		name, path, sheet, prefix string
		columns                   []string
		rows                      int
	}{
		{"student", "/accounts/import/template?type=student", "accounts", "student", []string{"phone", "name", "no", "org_id", "initial_password"}, 2},
		{"teacher", "/accounts/import/template?type=teacher", "accounts", "teacher", []string{"phone", "name", "no", "org_id", "title", "initial_password"}, 2},
		{"organization", "/org/import/template", "org", "org", []string{"kind", "name", "code_or_parent_id", "enrollment_year"}, 4},
	} {
		for _, format := range []string{"", "csv"} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, tc.path, nil)
				if format != "" {
					q := req.URL.Query()
					q.Set("format", format)
					req.URL.RawQuery = q.Encode()
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				kind, params, err := mime.ParseMediaType(w.Header().Get("Content-Disposition"))
				ext, contentType := ".xlsx", upload.XLSXContentType
				if format == "csv" {
					ext, contentType = ".csv", "text/csv; charset=utf-8"
				}
				if err != nil || kind != "attachment" || params["filename"] != tc.prefix+"_import_template"+ext || w.Header().Get("Content-Type") != contentType || w.Header().Get("X-Content-Type-Options") != "nosniff" {
					t.Fatalf("template headers: %v, %v", w.Header(), err)
				}
				var records [][]string
				if format == "csv" {
					records, err = readImportCSV(w.Body.Bytes(), 10)
				} else {
					book, openErr := excelize.OpenReader(bytes.NewReader(w.Body.Bytes()))
					if openErr != nil {
						t.Fatal(openErr)
					}
					sheets := book.GetSheetList()
					if closeErr := book.Close(); closeErr != nil || !slices.Equal(sheets, []string{tc.sheet}) {
						t.Fatalf("template sheets: %q, %v", sheets, closeErr)
					}
					records, err = readImportXLSX(t.Context(), w.Body.Bytes(), tc.sheet, 10)
				}
				if err != nil || len(records) != tc.rows || !slices.Equal(records[0], tc.columns) {
					t.Fatalf("template rows: %q, %v", records, err)
				}
			})
		}
	}
}

func TestAccountRoleNumbers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		baseIdentity  int16
		isSchoolAdmin bool
		want          []int16
	}{
		{name: "student", baseIdentity: BaseIdentityStudent, want: []int16{contracts.RoleNumStudent}},
		{name: "teacher", baseIdentity: BaseIdentityTeacher, want: []int16{contracts.RoleNumTeacher}},
		{name: "school administrator remains a teacher", baseIdentity: BaseIdentityTeacher, isSchoolAdmin: true, want: []int16{contracts.RoleNumSchoolAdmin, contracts.RoleNumTeacher}},
		{name: "unknown identity", baseIdentity: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := accountRoleNumbers(tc.baseIdentity, tc.isSchoolAdmin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("accountRoleNumbers(%d, %t) = %v, want %v", tc.baseIdentity, tc.isSchoolAdmin, got, tc.want)
			}
		})
	}
}

func TestPhoneBindingForPasswordLogin(t *testing.T) {
	store, svc := newLoginFlow(t, "existing password hash")
	const digits = "13800138000"
	enc, digest, err := svc.protectPhone("\t" + digits + "\u3000")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := svc.decryptPhone(enc)
	if err != nil || plain != digits {
		t.Fatal("stored phone was not normalized")
	}
	for _, input := range []string{digits, " " + digits, digits + "\n"} {
		lookup, err := svc.phoneHash(input)
		if err != nil || !bytes.Equal(lookup, digest) {
			t.Fatal("phone lookup does not match the saved number")
		}
	}
	for _, invalid := range []string{"13 800138000", "1380013800１", "138001380001"} {
		if _, err := svc.phoneHash(invalid); !errors.Is(err, apperr.ErrIdentityInvalidPhone) {
			t.Fatal("invalid phone reached credential lookup")
		}
	}
	prior := store.account
	prior.PhoneHash = digest
	store.account.PhoneHash, err = svc.phoneHash("13900139000")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := svc.finishPasswordLogin(ctx, 3, 7, digest, "unused", "device", "127.0.0.1"); !errors.Is(err, apperr.ErrIdentityInvalidCredentials) {
		t.Fatal("stale phone candidate reached password login")
	}
	if _, err := svc.issueTenantLogin(ctx, prior, digest, "device", "127.0.0.1"); !errors.Is(err, apperr.ErrIdentityInvalidCredentials) {
		t.Fatal("changed phone binding reached session issuance")
	}
	if len(store.sessions) != 1 || store.sessions[9].Status != SessionStatusActive || len(store.audits) != 0 {
		t.Fatal("stale credentials changed the existing session or audit")
	}
}

type auditAccount struct{ contracts.AccountInfo }

func (a auditAccount) GetAccount(context.Context, int64, int64) (contracts.AccountInfo, error) {
	return a.AccountInfo, nil
}

func TestAuditActorRequiresMatchingTenantAndAccount(t *testing.T) {
	ctx := tenant.WithContext(t.Context(), tenant.Identity{TenantID: 3, AccountID: 7})
	account := contracts.AccountInfo{TenantID: 3, AccountID: 7, Roles: []string{contracts.RoleTeacher, contracts.RoleSchoolAdmin}}
	if id, role, err := audit.ResolveActor(ctx, auditAccount{account}); err != nil || id != 7 || role != contracts.RoleNumSchoolAdmin {
		t.Fatalf("school administrator attribution: %d, %d, %v", id, role, err)
	}
	for _, other := range []tenant.Identity{{TenantID: 4, AccountID: 7}, {TenantID: 3, AccountID: 8}} {
		if _, _, err := audit.ResolveActor(tenant.WithContext(ctx, other), auditAccount{account}); !errors.Is(err, apperr.ErrAuditActorResolveFailed) {
			t.Fatalf("accepted mismatched account summary for %+v: %v", other, err)
		}
	}
}

func TestSessionAndAuditRejectInvalidClientAddressesBeforeWriting(t *testing.T) {
	t.Parallel()
	store := &txStore{}
	for _, input := range []string{"192.0.2.0/24", "127.0.0.1:8080", "not-an-ip", "fe80::1%eth0"} {
		if _, err := store.CreateAuthSession(context.Background(), CreateSessionInput{IP: input}); err == nil {
			t.Fatalf("tenant session accepted invalid host address %q", input)
		}
		if _, err := store.CreatePlatformAuthSession(context.Background(), CreatePlatformSessionInput{IP: input}); err == nil {
			t.Fatalf("platform session accepted invalid host address %q", input)
		}
		if err := store.WriteAudit(context.Background(), WriteAuditInput{IP: input}); err == nil {
			t.Fatalf("audit accepted invalid host address %q", input)
		}
	}
}

func TestClientIPCodecPreservesHostAddressesAndNull(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"127.0.0.1", "2001:db8::1"} {
		addr, err := pgtypex.IP(input)
		if err != nil || addr == nil || pgtypex.IPValue(addr) != input {
			t.Fatalf("IP round trip for %q: addr=%v err=%v", input, addr, err)
		}
	}
	addr, err := pgtypex.IP("")
	if err != nil || addr != nil || pgtypex.IPValue(addr) != "" {
		t.Fatalf("empty IP must map to SQL NULL: addr=%v err=%v", addr, err)
	}
}

// TestToSessionDTOMarksOnlyRequestingSession 覆盖租户会话与平台会话两条转换路径。
func TestToSessionDTOMarksOnlyRequestingSession(t *testing.T) {
	t.Parallel()

	const current = int64(910000000000000101)
	const other = int64(910000000000000102)

	if dto := ToSessionDTO(AuthSession{ID: current}, current); !dto.Current {
		t.Fatalf("租户会话 %d 是本次请求的会话,应标为当前设备", current)
	}
	if dto := ToSessionDTO(AuthSession{ID: other}, current); dto.Current {
		t.Fatalf("租户会话 %d 不是本次请求的会话,不应标为当前设备", other)
	}
	if dto := ToPlatformSessionDTO(PlatformAuthSession{ID: current}, current); !dto.Current {
		t.Fatalf("平台会话 %d 是本次请求的会话,应标为当前设备", current)
	}
	if dto := ToPlatformSessionDTO(PlatformAuthSession{ID: other}, current); dto.Current {
		t.Fatalf("平台会话 %d 不是本次请求的会话,不应标为当前设备", other)
	}
}

type loginFlowContextKey struct{}

type loginFlowStore struct {
	Store
	account              Account
	tenant               Tenant
	sessions             map[int64]AuthSession
	admin                PlatformAdmin
	platforms            map[int64]PlatformAuthSession
	audits               []WriteAuditInput
	clearErr, auditErr   error
	createErr, commitErr error
	sequence             int64
}

type loginFlowTx struct {
	TxStore
	store *loginFlowStore
}

func (s *loginFlowStore) Generate() int64 {
	s.sequence++
	return s.sequence + 100
}

func (s *loginFlowStore) TenantTx(ctx context.Context, tenantID int64, fn func(context.Context, TxStore) error) error {
	before := *s
	s.sessions = make(map[int64]AuthSession, len(before.sessions))
	maps.Copy(s.sessions, before.sessions)
	s.platforms = make(map[int64]PlatformAuthSession, len(before.platforms))
	maps.Copy(s.platforms, before.platforms)
	tx := &loginFlowTx{store: s}
	err := fn(context.WithValue(ctx, loginFlowContextKey{}, tx), tx)
	if err == nil {
		err = s.commitErr
	}
	if err != nil {
		*s = before
		return err
	}
	return nil
}

func (s *loginFlowStore) PlatformTx(ctx context.Context, fn func(context.Context, TxStore) error) error {
	return s.TenantTx(ctx, 0, fn)
}

func (s *loginFlowStore) PlatformTxIfPresent(ctx context.Context, fn func(context.Context, TxStore) error) (bool, error) {
	return s.TenantTxIfPresent(ctx, 0, fn)
}

func (s *loginFlowStore) TenantTxIfPresent(ctx context.Context, _ int64, fn func(context.Context, TxStore) error) (bool, error) {
	tx, ok := ctx.Value(loginFlowContextKey{}).(*loginFlowTx)
	if !ok {
		return false, nil
	}
	return true, fn(ctx, tx)
}

func (tx *loginFlowTx) GetTenantByID(context.Context, int64) (Tenant, error) {
	return tx.store.tenant, nil
}
func (tx *loginFlowTx) GetAccount(context.Context, int64) (Account, error) {
	return tx.store.account, nil
}
func (tx *loginFlowTx) LockAccount(context.Context, int64, int64) error { return nil }
func (tx *loginFlowTx) ClearPasswordFailure(context.Context, int64, int64) error {
	if tx.store.clearErr != nil {
		return tx.store.clearErr
	}
	tx.store.account.PwdFailedCount = 0
	tx.store.account.LockedUntil = nil
	return nil
}
func (tx *loginFlowTx) RevokeAccountSessions(context.Context, int64, int64) error {
	for id, session := range tx.store.sessions {
		session.Status = SessionStatusRevoked
		tx.store.sessions[id] = session
	}
	return nil
}
func (tx *loginFlowTx) CreateAuthSession(_ context.Context, in CreateSessionInput) (AuthSession, error) {
	if tx.store.createErr != nil {
		return AuthSession{}, tx.store.createErr
	}
	session := AuthSession{ID: in.ID, LoginID: in.LoginID, TenantID: in.TenantID, AccountID: in.AccountID, RefreshTokenHash: in.RefreshTokenHash, DeviceInfo: in.DeviceInfo, IP: in.IP, ExpireAt: in.ExpireAt, Status: SessionStatusActive}
	tx.store.sessions[session.ID] = session
	return session, nil
}

func (tx *loginFlowTx) GetAuthSessionByID(_ context.Context, _, id int64) (AuthSession, error) {
	return tx.store.sessions[id], nil
}

func (tx *loginFlowTx) RevokeAuthSession(_ context.Context, _, id int64) error {
	session := tx.store.sessions[id]
	if session.Status != SessionStatusActive {
		return apperr.ErrIdentitySessionInvalid
	}
	session.Status = SessionStatusRevoked
	tx.store.sessions[id] = session
	return nil
}

func (tx *loginFlowTx) LockPlatformAdmin(context.Context, int64) error { return nil }
func (tx *loginFlowTx) GetPlatformAdminByID(context.Context, int64) (PlatformAdmin, error) {
	return tx.store.admin, nil
}
func (tx *loginFlowTx) GetPlatformAuthSessionByID(_ context.Context, id int64) (PlatformAuthSession, error) {
	return tx.store.platforms[id], nil
}
func (tx *loginFlowTx) RevokePlatformSessions(context.Context, int64) error {
	for id, session := range tx.store.platforms {
		session.Status = SessionStatusRevoked
		tx.store.platforms[id] = session
	}
	return nil
}
func (tx *loginFlowTx) RevokePlatformAuthSession(_ context.Context, id int64) error {
	session := tx.store.platforms[id]
	if session.Status != SessionStatusActive {
		return apperr.ErrIdentitySessionInvalid
	}
	session.Status = SessionStatusRevoked
	tx.store.platforms[id] = session
	return nil
}
func (tx *loginFlowTx) CreatePlatformAuthSession(_ context.Context, in CreatePlatformSessionInput) (PlatformAuthSession, error) {
	if tx.store.createErr != nil {
		return PlatformAuthSession{}, tx.store.createErr
	}
	session := PlatformAuthSession{ID: in.ID, PlatformAdminID: in.PlatformAdminID, RefreshTokenHash: in.RefreshTokenHash, DeviceInfo: in.DeviceInfo, IP: in.IP, ExpireAt: in.ExpireAt, Status: SessionStatusActive}
	tx.store.platforms[session.ID] = session
	return session, nil
}
func (tx *loginFlowTx) WriteAudit(_ context.Context, in WriteAuditInput) error {
	if tx.store.auditErr != nil {
		return tx.store.auditErr
	}
	tx.store.audits = append(tx.store.audits, in)
	return nil
}

func newLoginFlow(t *testing.T, passwordHash string) (*loginFlowStore, *Service) {
	t.Helper()
	cipher, err := crypto.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	phone, err := cipher.Encrypt([]byte("13800138000"))
	if err != nil {
		t.Fatal(err)
	}
	store := &loginFlowStore{
		account:   Account{ID: 7, TenantID: 3, Status: AccountStatusActive, PasswordHash: passwordHash, PhoneEnc: phone, PwdFailedCount: 2},
		tenant:    Tenant{ID: 3, Status: TenantStatusActive, EnabledModules: []string{"teaching", "experiment", "contest", "sim", "grade"}},
		sessions:  map[int64]AuthSession{9: {ID: 9, LoginID: 8, TenantID: 3, AccountID: 7, Status: SessionStatusActive, ExpireAt: time.Now().Add(time.Hour)}},
		admin:     PlatformAdmin{ID: 7, Status: TenantStatusActive},
		platforms: map[int64]PlatformAuthSession{9: {ID: 9, PlatformAdminID: 7, Status: SessionStatusActive, ExpireAt: time.Now().Add(time.Hour)}},
	}
	cfg := config.AuthConfig{JWTSigningKey: "test-only-signing-key", JWTIssuer: "login-flow", AccessTTLMin: 15, RefreshTTLDay: 7}
	return store, &Service{store: store, ids: store, cipher: cipher, hmacKey: []byte("test-only-hmac-key"), auth: auth.NewManager(cfg), authCfg: cfg, auditWriter: &AuditWriter{store: store, ids: store}}
}

func TestRefreshCredentialsAndRollback(t *testing.T) {
	for _, platform := range []bool{false, true} {
		kind := "tenant"
		if platform {
			kind = "platform"
		}
		for _, scenario := range []string{"success", "replay", "replay audit failure", "hash failure", "create failure", "commit failure", "replay commit failure"} {
			t.Run(kind+"/"+scenario, func(t *testing.T) {
				store, svc := newLoginFlow(t, "")
				svc.deploy.Mode = config.DeployModeSaaS
				store.account.MustChangePwd = true
				failure := errors.New("storage unavailable")
				switch scenario {
				case "hash failure":
					svc.hmacKey = nil
				case "create failure":
					store.createErr = failure
				case "commit failure":
					store.commitErr = failure
				}
				if scenario == "replay" || scenario == "replay audit failure" || scenario == "replay commit failure" {
					old := store.sessions[9]
					old.Status = SessionStatusRevoked
					store.sessions[9] = old
					old.ID, old.Status = 10, SessionStatusActive
					store.sessions[10] = old
					oldPlatform := store.platforms[9]
					oldPlatform.Status = SessionStatusRevoked
					store.platforms[9] = oldPlatform
					oldPlatform.ID, oldPlatform.Status = 10, SessionStatusActive
					store.platforms[10] = oldPlatform
					if scenario == "replay audit failure" {
						store.auditErr = failure
					}
					if scenario == "replay commit failure" {
						store.commitErr = failure
					}
				}
				beforeSessions, beforePlatforms := store.sessions, store.platforms
				var out LoginResponse
				var err error
				if platform {
					out, err = svc.refreshPlatformSession(context.Background(), store.platforms[9], "refresh device", "127.0.0.1")
				} else {
					out, err = svc.refreshTenantSession(context.Background(), store.sessions[9], "refresh device", "127.0.0.1")
				}
				if scenario == "success" {
					if err != nil {
						t.Fatal(err)
					}
					claims, err := svc.auth.VerifyAccess(out.AccessToken)
					if err != nil {
						t.Fatal(err)
					}
					refreshHash, err := svc.hashSecret(out.RefreshToken)
					if err != nil {
						t.Fatal(err)
					}
					var gotHash []byte
					var device, ip string
					var active bool
					if platform {
						session := store.platforms[claims.SessionID]
						gotHash, device, ip = session.RefreshTokenHash, session.DeviceInfo, session.IP
						active = session.Status == SessionStatusActive && store.platforms[9].Status == SessionStatusRevoked
					} else {
						session := store.sessions[claims.SessionID]
						if session.ID == 9 || session.LoginID != beforeSessions[9].LoginID {
							t.Fatalf("refresh replaced the login instead of just the credential: %+v", session)
						}
						gotHash, device, ip = session.RefreshTokenHash, session.DeviceInfo, session.IP
						active = session.Status == SessionStatusActive && store.sessions[9].Status == SessionStatusRevoked
					}
					wantTenant := int64(3)
					if platform {
						wantTenant = 0
					}
					if !active || !bytes.Equal(gotHash, refreshHash) || bytes.Equal(gotHash, []byte(out.RefreshToken)) || device != "refresh device" || ip != "127.0.0.1" || claims.AccountID != 7 || claims.TenantID != wantTenant || claims.IsPlatform != platform || out.MustChangePwd != !platform {
						t.Fatal("refresh credentials do not match current authority or persisted session")
					}
					return
				}
				if err == nil || out.AccessToken != "" || out.RefreshToken != "" {
					t.Fatalf("failed refresh returned credentials: %v", err)
				}
				if scenario == "replay" {
					if !errors.Is(err, apperr.ErrIdentitySessionInvalid) || len(store.audits) != 1 || store.audits[0].Action != "auth.refresh.replay" {
						t.Fatalf("replay did not commit rejection and audit: %v", err)
					}
					if (platform && store.platforms[10].Status != SessionStatusRevoked) || (!platform && store.sessions[10].Status != SessionStatusRevoked) {
						t.Fatal("replay left rotated session active")
					}
					return
				}
				if scenario != "hash failure" && !errors.Is(err, failure) {
					t.Fatalf("lost storage error: %v", err)
				}
				if !reflect.DeepEqual(store.sessions, beforeSessions) || !reflect.DeepEqual(store.platforms, beforePlatforms) || len(store.audits) != 0 {
					t.Fatal("failed refresh committed rotation or replay revocation")
				}
			})
		}
	}
}

func (tx *loginFlowTx) UpdateAccountStatus(_ context.Context, current Account, next int16) error {
	if current.ID != tx.store.account.ID || current.TenantID != tx.store.account.TenantID || current.Status != tx.store.account.Status {
		return apperr.ErrIdentityAccountUpdateInvalid
	}
	tx.store.account.Status = next
	return nil
}

func TestSSOFirstLoginUsesLockedAccount(t *testing.T) {
	for _, scenario := range []string{"success", "audit failure", "changed binding", "disabled tenant"} {
		t.Run(scenario, func(t *testing.T) {
			store, svc := newLoginFlow(t, "")
			store.account.Status = AccountStatusPending
			store.account.No = "T008"
			matched := store.account
			store.account.Name = "current"
			store.account.BaseIdentity = BaseIdentityTeacher
			store.account.Roles = accountRoleNumbers(BaseIdentityTeacher, true)
			switch scenario {
			case "audit failure":
				store.auditErr = errors.New("audit unavailable")
			case "changed binding":
				store.account.No = "T009"
			case "disabled tenant":
				store.tenant.Status = TenantStatusDisabled
			}
			out, err := svc.finishSSOLogin(t.Context(), 3, matched, "device", "127.0.0.1")
			if scenario != "success" {
				if err == nil || out.AccessToken != "" || store.account.Status != AccountStatusPending || len(store.sessions) != 1 || store.sessions[9].Status != SessionStatusActive || len(store.audits) != 0 {
					t.Fatalf("failed SSO committed activation, session or audit changes: %v", err)
				}
				return
			}
			if err != nil || out.Account == nil || out.Account.Status != AccountStatusActive || store.account.Status != AccountStatusActive || out.Account.Name != store.account.Name || out.Account.PhoneMasked == "" || !reflect.DeepEqual(out.Account.Roles, store.account.Roles) || store.sessions[9].Status != SessionStatusRevoked || len(store.audits) != 1 {
				t.Fatalf("SSO did not commit the locked account and login together: %v", err)
			}
		})
	}
}

func TestPasswordLoginCommitsFailureResetWithSession(t *testing.T) {
	const password = "Password123"
	hash, err := crypto.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"success", "clear failure", "audit failure", "display failure"} {
		t.Run(scenario, func(t *testing.T) {
			store, svc := newLoginFlow(t, hash)
			failure := errors.New("storage unavailable")
			switch scenario {
			case "clear failure":
				store.clearErr = failure
			case "audit failure":
				store.auditErr = failure
			case "display failure":
				store.account.PhoneEnc = []byte("broken ciphertext")
			}
			before := store.account
			out, err := svc.finishPasswordLogin(context.Background(), 3, 7, nil, password, "device", "127.0.0.1")
			if scenario != "success" {
				if err == nil || out.AccessToken != "" || out.RefreshToken != "" {
					t.Fatalf("failed login returned credentials: %v", err)
				}
				if scenario != "display failure" && !errors.Is(err, failure) {
					t.Fatalf("lost storage error: %v", err)
				}
				if !reflect.DeepEqual(store.account, before) || len(store.sessions) != 1 || store.sessions[9].Status != SessionStatusActive || len(store.audits) != 0 {
					t.Fatalf("failed login committed account, session or audit changes: failures=%d sessions=%v audits=%v", store.account.PwdFailedCount, store.sessions, store.audits)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			claims, err := svc.auth.VerifyAccess(out.AccessToken)
			if err != nil {
				t.Fatal(err)
			}
			session := store.sessions[claims.SessionID]
			refreshHash, err := svc.hashSecret(out.RefreshToken)
			if err != nil {
				t.Fatal(err)
			}
			if claims.AccountID != 7 || claims.TenantID != 3 || session.Status != SessionStatusActive || !bytes.Equal(session.RefreshTokenHash, refreshHash) || bytes.Equal(session.RefreshTokenHash, []byte(out.RefreshToken)) || session.DeviceInfo != "device" || session.IP != "127.0.0.1" {
				t.Fatal("returned credentials do not match persisted session")
			}
			if store.account.PwdFailedCount != 0 || store.sessions[9].Status != SessionStatusRevoked || len(store.audits) != 1 || store.audits[0].Action != "auth.login" {
				t.Fatal("successful login did not commit failure reset, single-session replacement and audit together")
			}
		})
	}
}

func TestPersonalSessionRejections(t *testing.T) {
	svc := &Service{}
	for _, tc := range []struct {
		name                      string
		ctx                       context.Context
		password, sessions, phone error
	}{
		{"missing identity", context.Background(), apperr.ErrUnauthorized, apperr.ErrUnauthorized, apperr.ErrUnauthorized},
		{"tenant without account", tenant.WithContext(context.Background(), tenant.Identity{TenantID: 7}), apperr.ErrIdentitySessionContextMissing, apperr.ErrForbidden, apperr.ErrForbidden},
		{"platform without account", tenant.WithContext(context.Background(), tenant.Identity{IsPlatform: true}), apperr.ErrIdentitySessionContextMissing, apperr.ErrForbidden, apperr.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.GetMe(tc.ctx); err != tc.sessions {
				t.Errorf("profile: got %v, want %v", err, tc.sessions)
			}
			if err := svc.ChangeMyPassword(tc.ctx, 0, ChangePasswordRequest{}); err != tc.password {
				t.Errorf("change password: got %v, want %v", err, tc.password)
			}
			if _, err := svc.ListMySessions(tc.ctx, 3); err != tc.sessions {
				t.Errorf("sessions: got %v, want %v", err, tc.sessions)
			}
			if err := svc.ChangeMyPhone(tc.ctx, ChangePhoneRequest{}); err != tc.phone {
				t.Errorf("change phone: got %v, want %v", err, tc.phone)
			}
			if _, err := svc.resolveSMSSendTenant(tc.ctx, "", SMSSceneChangePhone, 0); err != tc.phone {
				t.Errorf("send code: got %v, want %v", err, tc.phone)
			}
		})
	}
}
