package contest

import (
	"context"
	"sort"
	"strings"
	"time"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/audit"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/ids"
	"chaimir/internal/platform/storeerr"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/timex"
)

const (
	ContestSafetyResolutionCompensate = "compensate"
	ContestSafetyResolutionReplay     = "replay"
)

func (s *Service) HandleSandboxImageRevoked(ctx context.Context, event contracts.SandboxImageRevokedEvent) error {
	eventID, validID := ids.Parse(strings.TrimSpace(event.EventID))
	if event.TenantID <= 0 || event.SandboxID <= 0 || !validID || eventID <= 0 || !auth.ValidSourceRef(event.SourceRef) || !auth.ValidScopeRef(event.ScopeRef) || event.Reason != "image_security_revoked" || event.RevokedAt.IsZero() {
		return apperr.ErrContestEventPayloadInvalid
	}
	if contracts.TenantModuleFromSourceRef(strings.TrimSpace(event.SourceRef)) != contracts.TenantModuleContest {
		return nil
	}
	event.EventID = ids.Format(eventID)
	return s.store.TenantTx(ctx, event.TenantID, func(ctx context.Context, tx TxStore) error {
		contest, err := tx.FindContestForSandboxSecurityRevoke(ctx, event.TenantID, event.SourceRef, event.ScopeRef)
		if err != nil {
			if storeerr.IsMissing(err) {
				return nil
			}
			return err
		}
		if contest.Status != ContestStatusRunning && contest.Status != ContestStatusFrozen && contest.Status != ContestStatusEnded {
			return nil
		}
		inserted, err := tx.RecordContestSafetyIncident(ctx, ContestSafetyIncident{TenantID: event.TenantID, EventID: event.EventID, ContestID: contest.ID, SandboxID: event.SandboxID, SourceRef: event.SourceRef, ScopeRef: event.ScopeRef, OccurredAt: event.RevokedAt})
		if err != nil {
			return err
		}
		if !inserted {
			return nil
		}
		operation := "contest.safety.impact"
		if !contest.SafetyPaused {
			contest, err = tx.PauseContestForSandboxSecurityRevoke(ctx, event.TenantID, contest.ID, event.RevokedAt, event.EventID)
			if err != nil {
				return err
			}
			operation = "contest.safety.pause"
		}
		recipients, err := contestSafetyRecipients(ctx, tx, event.TenantID, contest)
		if err != nil {
			return err
		}
		if err := s.enqueueContestSafetyNotifications(ctx, tx, contest, recipients, event.EventID, safetyNoticePaused); err != nil {
			return err
		}
		return s.writeAudit(ctx, event.TenantID, 0, audit.ActorRoleSystem, operation, auditTargetContest, contest.ID, map[string]any{
			"event_id": event.EventID, "sandbox_id": ids.Format(event.SandboxID), "reason": event.Reason,
			"source_ref": event.SourceRef, "scope_ref": event.ScopeRef, "revoked_at": event.RevokedAt, "recipients": recipients,
		})
	})
}

func (s *Service) ResolveContestSafety(ctx context.Context, contestID int64, mode string) (ContestDTO, error) {
	identity, err := tenant.RequireTenantAccount(ctx)
	if err != nil {
		return ContestDTO{}, err
	}
	mode = strings.TrimSpace(mode)
	if mode != ContestSafetyResolutionCompensate && mode != ContestSafetyResolutionReplay {
		return ContestDTO{}, apperr.ErrContestInvalid
	}
	var preparedFor Contest
	var digests []string
	if err := s.store.TenantTx(ctx, identity.TenantID, func(ctx context.Context, tx TxStore) error {
		var err error
		preparedFor, err = s.lockContestForManage(ctx, tx, identity.TenantID, identity.AccountID, contestID)
		if err != nil {
			return err
		}
		if !preparedFor.SafetyPaused || preparedFor.SafetyPauseStartedAt.IsZero() || preparedFor.Status < ContestStatusRunning || preparedFor.Status > ContestStatusEnded || (mode == ContestSafetyResolutionReplay && preparedFor.Mode != ContestModeBattle) {
			return apperr.ErrContestStateInvalid
		}
		problems, err := tx.ListContestProblems(ctx, identity.TenantID, contestID)
		if err != nil {
			return err
		}
		for _, problem := range problems {
			if problem.CompositionDigest != "" {
				digests = append(digests, problem.CompositionDigest)
			}
		}
		return nil
	}); err != nil {
		return ContestDTO{}, err
	}
	if err := s.sandbox.PrepareCompositions(ctx, digests); err != nil {
		return ContestDTO{}, apperr.ErrContestSandboxUnavailable.WithCause(err)
	}

	var item Contest
	var replayedMatchCount int
	var resolutionAt time.Time
	if err := s.store.TenantTx(ctx, identity.TenantID, func(ctx context.Context, tx TxStore) error {
		current, err := s.lockContestForManage(ctx, tx, identity.TenantID, identity.AccountID, contestID)
		if err != nil {
			return err
		}
		if !current.SafetyPaused || current.SafetyPauseStartedAt.IsZero() || current.Status < ContestStatusRunning || current.Status > ContestStatusEnded || current.SafetyPauseEventID != preparedFor.SafetyPauseEventID {
			return apperr.ErrContestStateInvalid
		}
		incidents, err := tx.ListOpenContestSafetyIncidents(ctx, identity.TenantID, contestID)
		if err != nil {
			return err
		}
		if len(incidents) == 0 {
			return apperr.ErrContestStateInvalid
		}
		if len(digests) > 0 {
			if err := s.sandbox.ValidateCompositionPublication(ctx, identity.TenantID, digests); err != nil {
				return apperr.ErrContestSandboxUnavailable.WithCause(err)
			}
		}
		resolutionAt = timex.Now()
		pausedFor := resolutionAt.Sub(current.SafetyPauseStartedAt).Seconds()
		if pausedFor < 0 {
			pausedFor = 0
		}
		eventIDs := make([]string, 0, len(incidents))
		for _, incident := range incidents {
			eventIDs = append(eventIDs, incident.EventID)
		}
		resolutionCode := int16(1)
		if mode == ContestSafetyResolutionReplay {
			resolutionCode = 2
		}
		if err := tx.ResolveOpenContestSafetyIncidents(ctx, identity.TenantID, contestID, resolutionAt, resolutionCode, identity.AccountID, pausedFor, int64(len(incidents))); err != nil {
			return err
		}
		if current.Mode == ContestModeBattle {
			matches, err := tx.ListUnfinishedBattleMatchesForReplay(ctx, identity.TenantID, contestID)
			if err != nil {
				return err
			}
			replayedMatchCount = len(matches)
			for _, match := range matches {
				if err := tx.SupersedeBattleMatchForReplay(ctx, identity.TenantID, match.ID); err != nil {
					return err
				}
				replayID := s.ids.Generate()
				sourceRef := battleSourceRef(replayID, resolutionAt)
				if _, err := tx.CreateReplayedBattleMatch(ctx, BattleMatch{ID: replayID, TenantID: identity.TenantID, ContestID: contestID, ProblemSeq: match.ProblemSeq, EntryAID: match.EntryAID, EntryBID: match.EntryBID, SourceRef: sourceRef, ScopeRef: sourceRef, MatchedAt: resolutionAt}); err != nil {
					return err
				}
			}
		}
		compensatedFor := 0.0
		if mode == ContestSafetyResolutionCompensate {
			compensatedFor = pausedFor
		}
		item, err = tx.ResumeContestAfterSafetyPause(ctx, identity.TenantID, contestID, compensatedFor, resolutionAt)
		if err != nil {
			return err
		}
		if item.Status == ContestStatusFrozen && current.Status != ContestStatusFrozen {
			ranks, err := s.listAllContestLadder(ctx, tx, identity.TenantID, contestID)
			if err != nil {
				return err
			}
			if _, err := s.saveLadderSnapshot(ctx, tx, identity.TenantID, contestID, ContestStatusFrozen, ranks); err != nil {
				return err
			}
		}
		actorRole := contracts.RoleNumTeacher
		isSchoolAdmin, err := s.isSchoolAdmin(ctx, identity.AccountID)
		if err != nil {
			return err
		}
		if isSchoolAdmin {
			actorRole = contracts.RoleNumSchoolAdmin
		}
		recipients, err := contestSafetyRecipients(ctx, tx, identity.TenantID, current)
		if err != nil {
			return err
		}
		if err := s.enqueueContestSafetyNotifications(ctx, tx, current, recipients, current.SafetyPauseEventID, safetyNoticeResumed); err != nil {
			return err
		}
		action := "contest.safety.compensate"
		detail := map[string]any{"event_ids": eventIDs, "paused_seconds": pausedFor, "compensated_seconds": compensatedFor, "paused_at": current.SafetyPauseStartedAt, "resumed_at": resolutionAt, "recipients": recipients, "replayed_match_count": replayedMatchCount}
		if mode == ContestSafetyResolutionReplay {
			action = "contest.safety.replay"
		}
		if err := s.writeAudit(ctx, identity.TenantID, identity.AccountID, actorRole, action, auditTargetContest, contestID, detail); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return ContestDTO{}, err
	}
	return contestDTOFromModel(item), nil
}

func contestSafetyRecipients(ctx context.Context, tx TxStore, tenantID int64, contest Contest) ([]ContestParticipant, error) {
	participants, err := tx.ListContestParticipantAccounts(ctx, tenantID, contest.ID)
	if err != nil {
		return nil, err
	}
	participants = append(participants, ContestParticipant{TenantID: tenantID, AccountID: contest.OrganizerID})
	unique := make(map[[2]int64]struct{}, len(participants))
	out := make([]ContestParticipant, 0, len(participants))
	for _, participant := range participants {
		key := [2]int64{participant.TenantID, participant.AccountID}
		if _, exists := unique[key]; exists {
			continue
		}
		unique[key] = struct{}{}
		out = append(out, participant)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TenantID == out[j].TenantID {
			return out[i].AccountID < out[j].AccountID
		}
		return out[i].TenantID < out[j].TenantID
	})
	return out, nil
}
