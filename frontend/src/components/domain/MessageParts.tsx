import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import type { DMARCAuthResultDTO, DMARCReportDTO, HeaderFieldDTO, MessagePartDTO, MessagePartsDTO } from '../../types';
import { formatBytes } from '../../utils/format';
import { Badge } from '../ui/Badge';
import { DateTime } from '../ui/DateTime';
import { DescriptionList } from '../ui/DescriptionList';
import { EmptyState } from '../ui/EmptyState';

/** Shared look of a raw text body (the text sections and the part contents). */
export const TEXT_BODY =
    'max-h-[70vh] overflow-auto whitespace-pre-wrap break-words rounded-md bg-well p-3 font-mono text-sm leading-relaxed text-ink';

/** Whether a part has content to show in a tab of its own (a leaf that reads as text and is not blank). */
export function partHasText(part: MessagePartDTO): boolean {
    return !part.binary && part.text.trim() !== '';
}

/** The name a part goes by: its file name, else its media type; entities of the original say so. */
export function usePartLabel() {
    const { t } = useTranslation();
    return (part: MessagePartDTO): string => {
        const name = part.filename || part.content_type;
        return part.in_original ? t('page.mailDetail.parts.inOriginal', { name }) : name;
    };
}

/** Fields in the order the message wrote them; a name may repeat. */
export function FieldList({ fields, emptyTitle }: { fields: HeaderFieldDTO[]; emptyTitle?: string }) {
    if (fields.length === 0) return emptyTitle ? <EmptyState title={emptyTitle} /> : null;
    return (
        <dl className='divide-y divide-line'>
            {fields.map((f, i) => (
                <div key={i} className='grid grid-cols-1 gap-1 py-2 sm:grid-cols-[12rem_1fr] sm:gap-4'>
                    <dt className='break-all font-mono text-sm font-semibold text-muted'>{f.name}</dt>
                    <dd className='min-w-0 whitespace-pre-wrap break-all font-mono text-sm text-ink'>
                        {f.value || <span className='text-muted'>-</span>}
                    </dd>
                </div>
            ))}
        </dl>
    );
}

function Section({ title, children }: { title: ReactNode; children: ReactNode }) {
    return (
        <section className='flex flex-col gap-2'>
            <h3 className='text-sm font-semibold text-muted'>{title}</h3>
            {children}
        </section>
    );
}

/** The raw text of a part under its decoded view. */
function RawText({ text, title }: { text: string; title?: string }) {
    const { t } = useTranslation();
    if (text.trim() === '') return null;
    return (
        <Section title={title ?? t('page.mailDetail.parts.raw')}>
            <pre className={TEXT_BODY}>{text}</pre>
        </Section>
    );
}

/** The delivery-status part: the fields of the notice, then each recipient block, then the raw part. */
export function DeliveryStatusView({ parts, part }: { parts: MessagePartsDTO; part: MessagePartDTO }) {
    const { t } = useTranslation();
    const ds = parts.delivery_status;
    return (
        <div className='flex flex-col gap-6'>
            {ds && ds.message.length > 0 && (
                <Section title={t('page.mailDetail.parts.dsnMessage')}>
                    <FieldList fields={ds.message} />
                </Section>
            )}
            {ds?.recipients.map((fields, i) => (
                <Section key={i} title={t('page.mailDetail.parts.dsnRecipient', { index: i + 1 })}>
                    <FieldList fields={fields} />
                </Section>
            ))}
            {!ds && <EmptyState title={t('page.mailDetail.parts.noFields')} />}
            <RawText text={part.text} />
        </div>
    );
}

/** The header block of the returned original (from the embedded message or a text/rfc822-headers part). */
export function OriginalHeadersView({ parts, part }: { parts: MessagePartsDTO; part: MessagePartDTO }) {
    const { t } = useTranslation();
    const original = parts.original;
    return (
        <div className='flex flex-col gap-6'>
            {original && (
                <p className='text-sm text-muted'>
                    {t('page.mailDetail.parts.originalSource', { source: original.source })}
                    {part.role === 'original_message' && ` ${t('page.mailDetail.parts.originalPartsHint')}`}
                </p>
            )}
            <Section title={t('page.mailDetail.parts.originalHeaders')}>
                <FieldList fields={original?.headers ?? []} emptyTitle={t('page.mailDetail.noHeaders')} />
            </Section>
            {part.role === 'original_headers' && <RawText text={part.text} />}
        </div>
    );
}

function authResults(list: DMARCAuthResultDTO[]): string {
    return list.map(a => [a.domain, a.scope && `(${a.scope})`, a.result].filter(Boolean).join(' ')).join('\n');
}

/** A DMARC aggregate report: its metadata and every record, then the raw document when it is text. */
export function DmarcReportView({ report, part }: { report: DMARCReportDTO | null; part: MessagePartDTO }) {
    const { t } = useTranslation();
    const raw = part.extracted ? (
        <RawText text={part.extracted} title={t('page.mailDetail.parts.rawExtracted')} />
    ) : (
        <RawText text={part.text} />
    );
    if (!report) return raw;
    const cell = 'border-b border-line px-2 py-1.5 align-top';
    return (
        <div className='flex flex-col gap-6'>
            <DescriptionList
                items={[
                    { label: t('page.mailDetail.parts.dmarc.org'), value: report.org_name || '-' },
                    {
                        label: t('page.mailDetail.parts.dmarc.reportId'),
                        value: <code className='break-all font-mono text-sm'>{report.report_id || '-'}</code>,
                    },
                    {
                        label: t('page.mailDetail.parts.dmarc.period'),
                        value: (
                            <span>
                                <DateTime value={report.begin_at} /> - <DateTime value={report.end_at} />
                            </span>
                        ),
                        wide: true,
                    },
                    { label: t('page.mailDetail.parts.dmarc.domain'), value: report.domain || '-' },
                    { label: t('page.mailDetail.parts.dmarc.policy'), value: report.policy || '-' },
                ]}
            />
            <Section title={t('page.mailDetail.parts.dmarc.records', { count: report.records.length })}>
                <div className='overflow-x-auto'>
                    <table className='w-full min-w-[64rem] border-collapse text-left text-sm'>
                        <thead className='text-muted'>
                            <tr>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.sourceIp')}</th>
                                <th className={`${cell} text-right`}>{t('page.mailDetail.parts.dmarc.count')}</th>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.disposition')}</th>
                                <th className={cell}>DKIM</th>
                                <th className={cell}>SPF</th>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.headerFrom')}</th>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.envelopeFrom')}</th>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.dkimAuth')}</th>
                                <th className={cell}>{t('page.mailDetail.parts.dmarc.spfAuth')}</th>
                            </tr>
                        </thead>
                        <tbody className='font-mono text-ink'>
                            {report.records.map((r, i) => (
                                <tr key={i}>
                                    <td className={`${cell} whitespace-nowrap`}>{r.source_ip || '-'}</td>
                                    <td className={`${cell} text-right`}>{r.count}</td>
                                    <td className={cell}>{r.disposition || '-'}</td>
                                    <td className={cell}>
                                        <Badge tone={r.dkim === 'pass' ? 'success' : 'danger'}>{r.dkim || '-'}</Badge>
                                    </td>
                                    <td className={cell}>
                                        <Badge tone={r.spf === 'pass' ? 'success' : 'danger'}>{r.spf || '-'}</Badge>
                                    </td>
                                    <td className={`${cell} break-all`}>{r.header_from || '-'}</td>
                                    <td className={`${cell} break-all`}>{r.envelope_from || '-'}</td>
                                    <td className={`${cell} whitespace-pre-wrap break-all`}>
                                        {authResults(r.dkim_results) || '-'}
                                    </td>
                                    <td className={`${cell} whitespace-pre-wrap break-all`}>
                                        {authResults(r.spf_results) || '-'}
                                    </td>
                                </tr>
                            ))}
                        </tbody>
                    </table>
                </div>
            </Section>
            {raw}
        </div>
    );
}

/**
 * The MIME structure: every entity in tree order with what the parser read
 * it as. onOpen is given for a part shown in a tab of its own.
 */
export function PartStructure({
    parts,
    tabOf,
    onOpen,
}: {
    parts: MessagePartDTO[];
    tabOf: (index: number) => string | null;
    onOpen: (tab: string) => void;
}) {
    const { t } = useTranslation();
    if (parts.length === 0) return <EmptyState title={t('page.mailDetail.parts.noParts')} />;
    const cell = 'border-b border-line px-2 py-1.5 align-top';
    return (
        <div className='overflow-x-auto'>
            <table className='w-full min-w-[48rem] border-collapse text-left text-sm'>
                <thead className='text-muted'>
                    <tr>
                        <th className={cell}>{t('page.mailDetail.parts.contentType')}</th>
                        <th className={cell}>{t('page.mailDetail.parts.filename')}</th>
                        <th className={cell}>{t('page.mailDetail.parts.charset')}</th>
                        <th className={`${cell} text-right`}>{t('page.mailDetail.parts.size')}</th>
                        <th className={cell}>{t('page.mailDetail.parts.readAs')}</th>
                        <th className={cell}>{t('page.mailDetail.parts.display')}</th>
                    </tr>
                </thead>
                <tbody>
                    {parts.map((p, i) => {
                        const tab = tabOf(i);
                        const leaf = p.role !== 'multipart' && p.role !== 'original_message';
                        return (
                            <tr key={i}>
                                <td className={`${cell} font-mono`}>
                                    <span style={{ paddingInlineStart: `${p.depth * 1.25}rem` }} className='break-all'>
                                        {p.content_type}
                                    </span>
                                    {p.disposition && <span className='ml-2 text-muted'>({p.disposition})</span>}
                                </td>
                                <td className={`${cell} break-all`}>{p.filename || '-'}</td>
                                <td className={`${cell} whitespace-nowrap`}>{p.charset || '-'}</td>
                                <td className={`${cell} text-right whitespace-nowrap`}>
                                    {leaf ? formatBytes(p.size) : '-'}
                                </td>
                                <td className={`${cell} whitespace-nowrap`}>
                                    {t(`value.partRole.${p.role}`)}
                                    {p.in_original && (
                                        <span className='ml-1 text-muted'>{t('page.mailDetail.parts.ofOriginal')}</span>
                                    )}
                                </td>
                                <td className={`${cell} whitespace-nowrap`}>
                                    {tab ? (
                                        <button
                                            type='button'
                                            onClick={() => onOpen(tab)}
                                            className='rounded text-accent underline-offset-2 hover:underline focus:outline-none focus-visible:ring-2 focus-visible:ring-accent'
                                        >
                                            {t('page.mailDetail.parts.open')}
                                        </button>
                                    ) : !leaf ? (
                                        <span className='text-muted'>-</span>
                                    ) : p.binary ? (
                                        <span className='text-muted'>{t('page.mailDetail.parts.binary')}</span>
                                    ) : (
                                        <span className='text-muted'>{t('page.mailDetail.parts.blank')}</span>
                                    )}
                                </td>
                            </tr>
                        );
                    })}
                </tbody>
            </table>
        </div>
    );
}
