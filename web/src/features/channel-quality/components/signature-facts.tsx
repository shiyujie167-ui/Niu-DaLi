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

import { formatTimestampToDate } from '@/lib/format'

import type { ThinkingSignature } from '../types'

const FORMAT_KEYS: Record<ThinkingSignature['format'], string> = {
  native: 'Claude signature format',
  protobuf: 'Unusual structure',
  opaque: 'No known structure',
  invalid: 'Not base64',
}

/** What a signature shows without the key that made it. */
export function SignatureFacts(props: { signature: ThinkingSignature }) {
  const { t } = useTranslation()
  const { signature } = props
  return (
    <span className='text-muted-foreground flex flex-wrap gap-x-2.5 gap-y-0.5 text-xs'>
      <code>{signature.digest}</code>
      <span className='tabular-nums'>
        {t('{{bytes}} bytes', { bytes: signature.bytes })}
      </span>
      <span>{t(FORMAT_KEYS[signature.format])}</span>
      {signature.model && <code>{signature.model}</code>}
      {signature.signed_at && (
        <span className='tabular-nums'>
          {t('Signed at {{time}}', {
            time: formatTimestampToDate(signature.signed_at),
          })}
        </span>
      )}
    </span>
  )
}
