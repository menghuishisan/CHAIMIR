export const TRANSFER_STATUS = {
  PENDING: 'pending',
  RUNNING: 'running',
  RETRYING: 'retrying',
  SUCCEEDED: 'succeeded',
  FAILED: 'failed',
} as const

export type TransferStatus = (typeof TRANSFER_STATUS)[keyof typeof TRANSFER_STATUS]
