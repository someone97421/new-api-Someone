import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { Dialog } from '@/components/dialog'
import { SubaccountLimitField } from '@/components/subaccount-limit-field'
import { useSubaccountLimit } from '@/components/subaccount-limit-state'
import { Button } from '@/components/ui/button'

import type { Subaccount } from '../types'

export function SubaccountLimitDialog(props: {
  account: Pick<Subaccount, 'username' | 'quota_limit'>
  pending: boolean
  onClose: () => void
  onSave: (value: number | null) => Promise<void>
}) {
  const { t } = useTranslation()
  const id = useId()
  const field = useSubaccountLimit(props.account.quota_limit)
  const canSave =
    !props.pending &&
    (field.unlimited || field.valid) &&
    field.limit !== props.account.quota_limit

  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open && !props.pending) props.onClose()
      }}
      title={t('Edit limit for {{username}}', {
        username: props.account.username,
      })}
      titleClassName='wrap-anywhere'
      contentClassName='sm:max-w-md'
      showCloseButton={!props.pending}
      footer={
        <>
          <Button
            variant='outline'
            disabled={props.pending}
            onClick={props.onClose}
          >
            {t('Cancel')}
          </Button>
          <Button type='submit' form={id} disabled={!canSave}>
            {t('Save')}
          </Button>
        </>
      }
    >
      <form
        id={id}
        className='grid gap-4'
        onSubmit={(event) => {
          event.preventDefault()
          if (canSave) void props.onSave(field.limit)
        }}
      >
        <SubaccountLimitField field={field} disabled={props.pending} />
      </form>
    </Dialog>
  )
}
