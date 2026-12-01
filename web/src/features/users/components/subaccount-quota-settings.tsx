/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'
import { SubaccountLimitDialog } from '@/features/profile/components/subaccount-limit-dialog'
import { formatQuota } from '@/lib/format'
import { handleServerError } from '@/lib/handle-server-error'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { updateSubaccountQuotaLimit } from '../api'
import type { User } from '../types'
import { ParentWalletLink } from './parent-wallet'

export function SubaccountQuotaSettings(props: {
  user: User
  parentId: number
  canEditLimit: boolean
  onSaved: () => Promise<void>
}) {
  const { t } = useTranslation()
  useSystemConfigStore((s) => s.config.currency)
  const [limitOpen, setLimitOpen] = useState(false)
  const balance = props.user.subaccount_balance
  const saveLimit = useMutation({
    mutationFn: (limit: number | null) =>
      updateSubaccountQuotaLimit(props.user.id, limit),
    onSuccess: async () => {
      toast.success(t('Saved successfully'))
      await props.onSaved()
      setLimitOpen(false)
    },
    onError: (error) => handleServerError(error),
  })

  let limit = t('Unavailable')
  if (balance) {
    limit =
      balance.quota_limit === null
        ? t('No quota limit')
        : formatQuota(balance.quota_limit)
  }

  return (
    <div className='grid gap-2'>
      <dl className='grid grid-cols-[1fr_auto] gap-x-4 gap-y-2 text-sm'>
        <dt>{t('Parent account:')}</dt>
        <dd className='text-right break-all'>
          {props.user.parent_username} #{props.parentId}
        </dd>
        <dt>{t('Available Balance')}</dt>
        <dd className='text-right tabular-nums'>
          {balance ? formatQuota(balance.available_quota) : t('Unavailable')}
        </dd>
        <dt>{t('Lifetime quota limit')}</dt>
        <dd className='text-right tabular-nums'>{limit}</dd>
      </dl>
      <div className='flex flex-wrap items-center gap-2'>
        {props.canEditLimit && balance && (
          <Button
            type='button'
            variant='outline'
            onClick={() => setLimitOpen(true)}
          >
            {t('Edit limit')}
          </Button>
        )}
        <ParentWalletLink parentId={props.parentId} />
      </div>
      {props.canEditLimit && balance && limitOpen && (
        // React submit events from the dialog portal bubble to the edit form.
        <div onSubmit={(event) => event.stopPropagation()}>
          <SubaccountLimitDialog
            account={{
              username: props.user.username,
              quota_limit: balance.quota_limit,
            }}
            pending={saveLimit.isPending}
            onClose={() => setLimitOpen(false)}
            onSave={async (value) => {
              await saveLimit.mutateAsync(value).catch(() => undefined)
            }}
          />
        </div>
      )}
    </div>
  )
}
