import { useTranslation } from 'react-i18next'

import { toIntlLocale } from '@/i18n/languages'
import { formatQuotaWithCurrency, getCurrencyDisplay } from '@/lib/currency'

export function SubaccountQuota(props: { value: number | null }) {
  const { t, i18n } = useTranslation()
  if (props.value === null) return t('Unlimited')
  const amount = formatQuotaWithCurrency(props.value, {
    abbreviate: false,
    digitsLarge: 8,
    digitsSmall: 12,
    locale: toIntlLocale(i18n.resolvedLanguage || i18n.language),
  })
  return getCurrencyDisplay().meta.kind === 'tokens'
    ? `${amount} ${t('Tokens')}`
    : amount
}
