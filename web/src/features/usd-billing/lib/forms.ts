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
import { z } from 'zod'

// Parse the decimal digits directly. Floating point multiplication could, for
// example, turn 0.29% into a fractional number of basis points.
const percent = z
  .string()
  .trim()
  .regex(/^(?:0|[1-9]\d{0,2})(?:\.\d{1,2})?$/)
  .transform((value) => {
    const [whole, fraction = ''] = value.split('.')
    return Number(whole + fraction.padEnd(2, '0'))
  })
  .pipe(z.number().int().min(1).max(10000))

export const ratesSchema = z.object({
  // Index by position, not by group: "." is a valid part of a group name
  // but denotes nested paths in react-hook-form.
  percentages: z.array(z.union([z.literal(''), percent])),
})

export const creditSchema = z.object({
  amount: z
    .string()
    .trim()
    .regex(/^(?:0|[1-9]\d{0,6})(?:\.\d{1,2})?$/)
    .refine((value) => Number(value) > 0 && Number(value) <= 1_000_000),
  receipt: z
    .string()
    .trim()
    .regex(/^[a-zA-Z0-9._-]{6,64}$/),
})

export type Credit = z.infer<typeof creditSchema>
export type RateForm = z.input<typeof ratesSchema>
