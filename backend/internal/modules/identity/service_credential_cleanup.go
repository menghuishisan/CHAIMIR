// identity service_credential_cleanup 文件实现短期身份凭据的有界过期清理。
package identity

import (
	"context"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/intx"
)

// RunCredentialCleanupOnce 批量清理已过期短信和激活码,不触碰仍有效的凭据。
func (s *Service) RunCredentialCleanupOnce(ctx context.Context) error {
	batchSize, ok := intx.Int32(s.cfg.CredentialCleanupBatchSize)
	if !ok || batchSize <= 0 {
		return apperr.ErrInternal
	}
	return s.store.PrivilegedTx(ctx, func(ctx context.Context, tx TxStore) error {
		if _, err := tx.DeleteExpiredSMSCodes(ctx, batchSize); err != nil {
			return err
		}
		_, err := tx.DeleteExpiredActivationCodes(ctx, batchSize)
		return err
	})
}
