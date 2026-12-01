import { WalletCards } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { SubaccountQuota } from '@/components/subaccount-quota'
import { TitledCard } from '@/components/ui/titled-card'

import type { SubaccountBalance } from '../types'

export function SubaccountWalletCard(props: { balance: SubaccountBalance }) {
  const { t } = useTranslation()
  const balance = props.balance
  const reserved = Math.max(0, balance.occupied_quota - balance.used_quota)
  const metrics = [
    { label: t('Available Balance'), value: balance.available_quota },
    { label: t('Lifetime quota limit'), value: balance.quota_limit },
    { label: t('Total Usage'), value: balance.used_quota },
  ]
  if (reserved > 0) {
    metrics.push({ label: t('Reserved for pending requests'), value: reserved })
  }

  let hint: string | undefined
  if (balance.available_quota <= 0) {
    if (
      balance.quota_limit !== null &&
      balance.used_quota >= balance.quota_limit
    ) {
      hint = t(
        'You have reached your lifetime limit. Ask the parent account to raise it.'
      )
    } else if (reserved > 0) {
      hint = t(
        'Wait for pending requests to settle. If the balance stays at zero, ask the parent account to check the shared wallet and your limit.'
      )
    } else {
      hint = t(
        'The shared wallet has no available balance. Ask the parent account to top it up.'
      )
    }
  }
  return (
    <TitledCard
      title={t('Shared wallet')}
      description={t('Usage is charged to the parent wallet.')}
      icon={<WalletCards aria-hidden='true' />}
    >
      <dl className='grid gap-x-6 gap-y-4 sm:grid-cols-2 xl:grid-cols-4'>
        {metrics.map((metric) => (
          <div key={metric.label} className='min-w-0'>
            <dt className='text-muted-foreground text-sm'>{metric.label}</dt>
            <dd className='mt-1 font-mono text-xl font-semibold wrap-anywhere tabular-nums'>
              <SubaccountQuota value={metric.value} />
            </dd>
          </div>
        ))}
      </dl>
      {hint && (
        <p className='text-muted-foreground mt-4 border-t pt-3 text-sm'>
          {hint}
        </p>
      )}
    </TitledCard>
  )
}
