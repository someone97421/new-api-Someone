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
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { useTranslation } from 'react-i18next'

import {
  SideDrawerSection,
  sideDrawerContentClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { buttonVariants } from '@/components/ui/button'
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import { formatQuota } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import { requireServerSuccess } from '@/lib/server-error-message'
import { cn } from '@/lib/utils'
import { useAuthStore } from '@/stores/auth-store'
import { useSystemConfigStore } from '@/stores/system-config-store'

import { getUser } from '../api'

export function ParentWalletLink(props: { parentId: number }) {
  const { t } = useTranslation()
  const isRoot = useAuthStore((s) => s.auth.user?.role === ROLE.SUPER_ADMIN)
  if (!isRoot) return null

  return (
    <Link
      from='/users/'
      to='/users'
      search={(prev) => ({ ...prev, walletUserId: props.parentId })}
      className={cn(
        buttonVariants({ variant: 'link', size: 'xs' }),
        'h-auto min-h-6 self-start px-0'
      )}
    >
      {t('View parent wallet')}
    </Link>
  )
}

export function ParentWalletDrawer(props: {
  userId: number
  onClose: () => void
}) {
  const { t } = useTranslation()
  useSystemConfigStore((s) => s.config.currency)
  const wallet = useQuery({
    queryKey: ['parent-wallet', props.userId],
    queryFn: async () => {
      const result = requireServerSuccess(await getUser(props.userId))
      const user = result.data
      if (!user || (user.parent_id ?? 0) > 0) throw new Error(t('Unavailable'))
      return user
    },
    meta: { errorToast: false },
    staleTime: 0,
  })

  return (
    <Sheet open onOpenChange={(open) => !open && props.onClose()}>
      <SheetContent className={sideDrawerContentClassName('sm:max-w-md')}>
        <SheetHeader className={sideDrawerHeaderClassName()}>
          <SheetTitle>{t('Parent wallet')}</SheetTitle>
        </SheetHeader>
        <SideDrawerSection>
          {wallet.isPending && <LoadingState />}
          {wallet.isError && (
            <ErrorState
              title={t('Failed to load')}
              onRetry={() => void wallet.refetch()}
            />
          )}
          {wallet.isSuccess && (
            <dl className='grid grid-cols-[1fr_auto] gap-x-4 gap-y-2 text-sm'>
              <dt>{t('Parent account:')}</dt>
              <dd className='text-right break-all'>
                {wallet.data.username} #{wallet.data.id}
              </dd>
              <dt>{t('Available Balance')}</dt>
              <dd className='text-right tabular-nums'>
                {formatQuota(wallet.data.quota)}
              </dd>
            </dl>
          )}
        </SideDrawerSection>
      </SheetContent>
    </Sheet>
  )
}
