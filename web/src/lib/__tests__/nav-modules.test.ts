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
import { expect, test } from 'vitest'

import { getModuleAccessFromStatus } from '../nav-modules'

test.each([
  { name: 'nothing saved', saved: undefined, enabled: false },
  {
    name: 'settings saved before the page existed',
    saved: '{"pricing":{"enabled":true,"requireAuth":false}}',
    enabled: false,
  },
  {
    name: 'turned on by an admin',
    saved: '{"claudeCheck":{"enabled":true,"requireAuth":false}}',
    enabled: true,
  },
])('the public Claude test with $name: $enabled', ({ saved, enabled }) => {
  expect(
    getModuleAccessFromStatus({ HeaderNavModules: saved }, 'claudeCheck')
  ).toEqual({ enabled, requireAuth: false })
})
