package contest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/eventbus"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/intx"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
	"chaimir/pkg/logging"
	"chaimir/pkg/textx"
)

const (
	safetyNoticePaused        int16 = 1
	safetyNoticeResumed       int16 = 2
	safetyAudienceOrganizer   int16 = 1
	safetyAudienceParticipant int16 = 2
)

func (s *Service) enqueueContestSafetyNotifications(ctx context.Context, tx TxStore, contest Contest, recipients []ContestParticipant, eventID string, kind int16) error {
	type audienceKey struct {
		tenantID int64
		audience int16
	}
	groups := make(map[audienceKey][]int64)
	for _, recipient := range recipients {
		audience := safetyAudienceParticipant
		if recipient.TenantID == contest.TenantID && recipient.AccountID == contest.OrganizerID {
			audience = safetyAudienceOrganizer
		}
		key := audienceKey{recipient.TenantID, audience}
		groups[key] = append(groups[key], recipient.AccountID)
	}
	keys := make([]audienceKey, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b audienceKey) int {
		if result := cmp.Compare(a.tenantID, b.tenantID); result != 0 {
			return result
		}
		return cmp.Compare(a.audience, b.audience)
	})
	typ, requestKind := "contest.safety_paused", "safety"
	if kind == safetyNoticeResumed {
		typ, requestKind = "contest.safety_resumed", "safety-resolved"
	}
	for _, key := range keys {
		role := "student"
		if key.audience == safetyAudienceOrganizer {
			role = "teacher"
		}
		event := contracts.NotifySendRequestedEvent{
			RequestID: fmt.Sprintf("contest:%04d:%s:%s_%d", contest.SafetyPauseStartedAt.Year(), requestKind, eventID, key.audience),
			TenantID:  key.tenantID, TraceID: logging.TraceFromContext(ctx), Type: typ, Receivers: groups[key],
			Params: map[string]string{"contest": contest.Name}, Link: "/" + role + "/contests/" + ids.Format(contest.ID),
		}
		if err := tx.CreateContestSafetyNotification(ctx, ContestSafetyNotification{TenantID: contest.TenantID, ContestID: contest.ID, EventID: eventID, NoticeKind: kind, RecipientTenantID: key.tenantID, Audience: key.audience, Payload: event}); err != nil {
			return err
		}
	}
	return nil
}

// RunSafetyNotificationsOnce delivers a bounded batch of committed requests; one failure does not block other contests.
func (s *Service) RunSafetyNotificationsOnce(ctx context.Context) error {
	limit, validLimit := intx.Int32(s.cfg.MatchmakerBatchSize)
	maxAttempts, validAttempts := intx.Int32(s.cfg.AsyncMaxAttempts)
	if !validLimit || limit <= 0 || !validAttempts || maxAttempts <= 0 {
		return apperr.ErrContestNotifyFailed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var pending []ContestSafetyNotificationRef
	if err := s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		var err error
		pending, err = tx.ListPendingContestSafetyNotifications(ctx, limit, maxAttempts, timex.Now())
		return err
	}); err != nil {
		return err
	}
	var failures error
	for _, item := range pending {
		if err := ctx.Err(); err != nil {
			return errors.Join(failures, err)
		}
		if err := s.publishContestSafetyNotification(ctx, item, maxAttempts); err != nil {
			failures = errors.Join(failures, fmt.Errorf("投递竞赛安全通知失败 tenant_id=%d notification_id=%d: %w", item.TenantID, item.ID, err))
		}
	}
	return errors.Join(failures, ctx.Err())
}

func (s *Service) publishContestSafetyNotification(ctx context.Context, item ContestSafetyNotificationRef, maxAttempts int32) error {
	var deliveryErr error
	commitErr := s.store.TenantTx(ctx, item.TenantID, func(ctx context.Context, tx TxStore) error {
		payload, err := tx.LockPendingContestSafetyNotification(ctx, item.TenantID, item.ID, maxAttempts, timex.Now())
		if err != nil {
			if storeerr.IsMissing(err) {
				return nil
			}
			return err
		}
		var event contracts.NotifySendRequestedEvent
		deliveryErr = eventbus.Decode(payload, &event, apperr.ErrContestNotifyFailed)
		if deliveryErr == nil {
			deliveryErr = s.bus.Publish(logging.WithTrace(ctx, event.TraceID), contracts.SubjectNotifySendRequested, event)
		}
		reason := ""
		if deliveryErr != nil {
			reason = textx.TruncateRunes(logging.ErrorText(deliveryErr), 255)
		}
		// A broker ACK followed by an uncertain commit deliberately retries this same frozen M10 request.
		return tx.CompleteContestSafetyNotificationAttempt(ctx, item.TenantID, item.ID, deliveryErr == nil, reason, timex.Now().Add(time.Duration(s.cfg.MatchmakerPollIntervalSeconds)*time.Second))
	})
	return errors.Join(deliveryErr, commitErr)
}

// RetryContestSafetyNotifications requeues exhausted deliveries under contest management authority without changing the safety decision.
func (s *Service) RetryContestSafetyNotifications(ctx context.Context, contestID int64) (ContestSafetyNotificationRetryDTO, error) {
	identity, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ContestSafetyNotificationRetryDTO{}, err
	}
	maxAttempts, valid := intx.Int32(s.cfg.AsyncMaxAttempts)
	if !valid || maxAttempts <= 0 {
		return ContestSafetyNotificationRetryDTO{}, apperr.ErrContestNotifyFailed
	}
	var count int64
	err = s.store.TenantTx(ctx, identity.TenantID, func(ctx context.Context, tx TxStore) error {
		if _, err := s.lockContestForManage(ctx, tx, identity.TenantID, identity.AccountID, contestID); err != nil {
			return err
		}
		var err error
		count, err = tx.RetryFailedContestSafetyNotifications(ctx, identity.TenantID, contestID, maxAttempts)
		if err != nil {
			return err
		}
		actorRole := contracts.RoleNumTeacher
		isSchoolAdmin, err := s.isSchoolAdmin(ctx, identity.AccountID)
		if err != nil {
			return err
		}
		if isSchoolAdmin {
			actorRole = contracts.RoleNumSchoolAdmin
		}
		return s.writeAudit(ctx, identity.TenantID, identity.AccountID, actorRole, "contest.safety.notifications.retry", auditTargetContest, contestID, map[string]any{"retried_count": count})
	})
	return ContestSafetyNotificationRetryDTO{RetriedCount: count}, err
}
