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
import { expect, it } from 'vitest'

import { creditSchema, ratesSchema } from '../lib/forms'

it('maps payable percentages to basis points without rounding or inverting the rate', () => {
  expect(
    ratesSchema.parse({ percentages: ['25', '0.29', '100.00', '0.01', ''] })
  ).toEqual({ percentages: [2500, 29, 10000, 1, ''] })
})

it.each(['0', '-1', '100.01', '0.001', '2e1', '25%', ' '])(
  'rejects an invalid rate: %s',
  (value) => {
    expect(ratesSchema.safeParse({ percentages: [value] }).success).toBe(false)
  }
)

it.each(['0', '0.00', '0.001', '01.00', '1e3', '-1', '1000000.01'])(
  'rejects invalid USD credit: %s',
  (amount) => {
    expect(creditSchema.safeParse({ amount, receipt: 'ORD-123' }).success).toBe(
      false
    )
  }
)

it.each(['0.01', '1000000.00'])(
  'preserves the exact amount %s and receipt',
  (amount) => {
    expect(creditSchema.parse({ amount, receipt: ' REF_2026.1-2 ' })).toEqual({
      amount,
      receipt: 'REF_2026.1-2',
    })
  }
)

it.each(['short', 'a'.repeat(65), 'a:b:c:d', 'a bbbbb'])(
  'rejects invalid receipt: %s',
  (receipt) => {
    expect(creditSchema.safeParse({ amount: '1', receipt }).success).toBe(false)
  }
)
