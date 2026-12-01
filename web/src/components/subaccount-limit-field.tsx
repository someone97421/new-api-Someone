import { useId } from 'react'
import { useTranslation } from 'react-i18next'

import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { SettingsSwitchField } from '@/features/system-settings/components/settings-form-layout'
import { getCurrencyLabel } from '@/lib/currency'

import type { useSubaccountLimit } from './subaccount-limit-state'

export function SubaccountLimitField(props: {
  field: ReturnType<typeof useSubaccountLimit>
  disabled: boolean
}) {
  const { t } = useTranslation()
  const id = useId()
  const field = props.field
  return (
    <div className='grid gap-2'>
      <SettingsSwitchField
        controlId={`${id}-unlimited`}
        label={t('Unlimited Quota')}
        checked={field.unlimited}
        onCheckedChange={field.setUnlimited}
        disabled={props.disabled}
        description={t(
          'New requests are checked against the limit. In-flight requests may settle above it.'
        )}
      />
      {!field.unlimited && (
        <div className='grid gap-2'>
          <Label htmlFor={id}>
            {t('Lifetime quota limit')} (
            {field.tokens ? t('Tokens') : getCurrencyLabel()})
          </Label>
          <Input
            id={id}
            type='number'
            required
            min={0}
            step={field.tokens ? 1 : 'any'}
            value={field.amount}
            aria-invalid={field.amount !== '' && !field.valid}
            aria-describedby={`${id}-unlimited-description`}
            disabled={props.disabled}
            onChange={(event) => field.setAmount(event.target.value)}
          />
        </div>
      )}
    </div>
  )
}
