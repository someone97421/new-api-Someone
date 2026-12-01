import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { SubaccountWalletCard } from '../components/subaccount-wallet-card'

afterEach(cleanup)

it('shows only the unsettled portion of occupied quota as reserved', () => {
  const balance = {
    available_quota: 0,
    quota_limit: 2000000,
    used_quota: 500000,
    occupied_quota: 1500000,
  }
  const { rerender } = render(<SubaccountWalletCard balance={balance} />)
  expect(
    screen.getByText('Reserved for pending requests').nextElementSibling
      ?.textContent
  ).toMatch(/2(?:\.0+)?$/)
  expect(screen.getByText(/Wait for pending requests/)).toBeTruthy()
  rerender(
    <SubaccountWalletCard
      balance={{ ...balance, occupied_quota: balance.used_quota }}
    />
  )
  expect(screen.queryByText('Reserved for pending requests')).toBeNull()
  expect(screen.getByText(/Ask the parent account to top it up/)).toBeTruthy()
})

it('distinguishes an explicit zero limit from unlimited quota', () => {
  const balance = {
    available_quota: 0,
    quota_limit: 0,
    used_quota: 0,
    occupied_quota: 0,
  }
  const { rerender } = render(<SubaccountWalletCard balance={balance} />)
  expect(screen.getByText(/Ask the parent account to raise it/)).toBeTruthy()
  rerender(<SubaccountWalletCard balance={{ ...balance, quota_limit: null }} />)
  expect(screen.getByText('Unlimited')).toBeTruthy()
  expect(screen.getByText(/Ask the parent account to top it up/)).toBeTruthy()
})
