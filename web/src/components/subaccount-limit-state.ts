import { useState } from 'react'

import { getCurrencyDisplay } from '@/lib/currency'
import { parseQuotaFromDollars, quotaUnitsToDollars } from '@/lib/format'

export function useSubaccountLimit(initial: number | null) {
  const [unlimited, setUnlimited] = useState(initial === null)
  const [amount, setAmount] = useState(() =>
    initial === null ? '' : String(quotaUnitsToDollars(initial))
  )
  const tokens = getCurrencyDisplay().meta.kind === 'tokens'
  const value = Number(amount)
  const quota = parseQuotaFromDollars(value)
  const valid =
    amount !== '' &&
    Number.isFinite(value) &&
    value >= 0 &&
    Number.isSafeInteger(quota) &&
    (value === 0 || quota > 0) &&
    (!tokens || Number.isInteger(value))
  return {
    unlimited,
    setUnlimited,
    amount,
    setAmount,
    tokens,
    valid,
    limit: unlimited ? null : quota,
  }
}
