import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import { SubaccountsCard } from '../components/subaccounts-card'

const child = {
  id: 8,
  username: 'child',
  status: 1,
  used_quota: 10,
  available_quota: 500000,
  quota_limit: null,
  request_count: 17,
}
const endpoint = '/api/user/self/subaccounts'

function renderCard() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  })
  render(
    <QueryClientProvider client={client}>
      <SubaccountsCard parentId={1} />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

it.each([
  { input: null, limit: null },
  { input: '0', limit: 0 },
  { input: '2', limit: 1000000 },
])(
  'creates a child with limit $limit in one request',
  async ({ input, limit }) => {
    vi.spyOn(api, 'get')
      .mockResolvedValueOnce({ data: { success: true, data: [] } })
      .mockResolvedValue({ data: { success: true, data: [child] } })
    const post = vi
      .spyOn(api, 'post')
      .mockResolvedValue({ data: { success: true, data: child } })
    const user = renderCard()
    await screen.findByText('No subaccounts yet')
    await user.click(screen.getByRole('button', { name: 'Create subaccount' }))
    if (input !== null) {
      await user.click(screen.getByRole('switch', { name: 'Unlimited Quota' }))
      await user.type(screen.getByRole('spinbutton'), input)
    }
    await user.type(screen.getByLabelText('Username'), child.username)
    await user.type(
      screen.getByLabelText('Password', { exact: true }),
      'example-password'
    )
    await user.click(screen.getByRole('button', { name: 'Create subaccount' }))
    expect(await screen.findByText('17')).toBeTruthy()
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith(
      endpoint,
      {
        username: child.username,
        password: 'example-password',
        quota_limit: limit,
      },
      expect.objectContaining({ singleUseAuthorization: true })
    )
  }
)

it('requires confirmation to disable a child and removes its disable action on success', async () => {
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({ data: { success: true, data: [child] } })
    .mockResolvedValue({
      data: { success: true, data: [{ ...child, status: 2 }] },
    })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true, data: null } })
  const user = renderCard()
  await user.click(
    await screen.findByRole('button', { name: /Disable.*child/ })
  )
  expect(post).not.toHaveBeenCalled()
  await user.click(
    within(screen.getByRole('alertdialog')).getByRole('button', {
      name: 'Disable',
    })
  )
  expect(await screen.findByText('Disabled')).toBeTruthy()
  expect(screen.queryByRole('button', { name: /Disable.*child/ })).toBeNull()
  expect(post).toHaveBeenCalledWith(
    `${endpoint}/8/disable`,
    undefined,
    expect.anything()
  )
})

it('clears the new password and offers sign-out when the server requires a fresh login', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data: [] } })
  const post = vi.spyOn(api, 'post').mockRejectedValue({
    isAxiosError: true,
    response: {
      status: 403,
      data: {
        code: 'RECENT_LOGIN_REQUIRED',
        message: 'Please sign in again.',
      },
    },
  })
  const user = renderCard()
  await user.click(screen.getByRole('button', { name: 'Create subaccount' }))
  await user.type(screen.getByLabelText('Username'), 'child')
  const password = screen.getByLabelText<HTMLInputElement>('Password', {
    exact: true,
  })
  await user.type(password, 'example-password')
  await user.click(screen.getByRole('button', { name: 'Create subaccount' }))
  expect(await screen.findByText('Please sign in again.')).toBeTruthy()
  expect(password.value).toBe('')
  expect(screen.getByRole('button', { name: 'Sign out' })).toBeTruthy()
  expect(post).toHaveBeenCalledTimes(1)
})

it.each([
  { input: '0', expected: 0 },
  { input: '0.000002', expected: 1 },
])(
  'saves $input USD as $expected raw quota units',
  async ({ input, expected }) => {
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: [child] },
    })
    const put = vi
      .spyOn(api, 'put')
      .mockResolvedValue({ data: { success: true } })
    const user = renderCard()
    await user.click(
      await screen.findByRole('button', { name: /Edit limit.*child/ })
    )
    const dialog = within(screen.getByRole('dialog'))
    await user.click(dialog.getByRole('switch', { name: 'Unlimited Quota' }))
    const save = dialog.getByRole<HTMLButtonElement>('button', { name: 'Save' })
    expect(save.disabled).toBe(true)
    await user.type(
      dialog.getByRole('spinbutton', { name: /Lifetime quota limit.*USD/ }),
      input
    )
    await user.click(save)
    expect(put).toHaveBeenCalledWith(
      `${endpoint}/8/quota-limit`,
      { quota_limit: expected },
      expect.anything()
    )
  }
)

it('removes a zero limit by sending an explicit null', async () => {
  vi.spyOn(api, 'get')
    .mockResolvedValueOnce({
      data: { success: true, data: [{ ...child, quota_limit: 0 }] },
    })
    .mockResolvedValue({ data: { success: true, data: [child] } })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  const user = renderCard()
  await user.click(
    await screen.findByRole('button', { name: /Edit limit.*child/ })
  )
  const dialog = within(screen.getByRole('dialog'))
  expect(dialog.getByRole<HTMLInputElement>('spinbutton').value).toBe('0')
  await user.click(dialog.getByRole('switch', { name: 'Unlimited Quota' }))
  await user.click(dialog.getByRole('button', { name: 'Save' }))
  expect(put).toHaveBeenCalledWith(
    `${endpoint}/8/quota-limit`,
    { quota_limit: null },
    expect.anything()
  )
  expect(await screen.findByText('Unlimited')).toBeTruthy()
})
