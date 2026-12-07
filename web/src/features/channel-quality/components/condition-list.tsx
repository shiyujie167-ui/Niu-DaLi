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
import { useTranslation } from 'react-i18next'

import type { CheckItem } from '../types'
import { StateIcon } from './check-state'
import { Rise } from './motion-primitives'

/** Every condition of a check, with what was expected and what came back. */
export function ConditionList(props: { items: CheckItem[] }) {
  const { t } = useTranslation()
  return (
    <section>
      <h4 className='text-muted-foreground mb-1 text-xs'>{t('Conditions')}</h4>
      <ul className='divide-y rounded-lg border'>
        {props.items.map((item, index) => (
          <li
            // oxlint-disable-next-line react/no-array-index-key -- Conditions can share a name, and their order never changes.
            key={`${item.name}-${index}`}
          >
            <Rise
              delay={Math.min(index, 12) * 0.03}
              className='flex gap-2.5 px-3 py-2 text-sm'
            >
              <StateIcon state={item.status} className='mt-0.5 self-start' />
              <span className='min-w-0 flex-1'>
                <span className='block font-medium break-words'>
                  {t(item.name)}
                </span>
                <span className='text-muted-foreground grid gap-x-4 text-xs sm:grid-cols-2'>
                  {item.expected && (
                    <span className='break-words'>
                      {t('Expected')}: <code>{item.expected}</code>
                    </span>
                  )}
                  {item.actual && (
                    <span className='break-words'>
                      {t('Actual')}: <code>{item.actual}</code>
                    </span>
                  )}
                </span>
              </span>
            </Rise>
          </li>
        ))}
      </ul>
    </section>
  )
}
