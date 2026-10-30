import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useParams } from 'react-router-dom';
import { getMailbox, getMessage, messageHtmlUrl, messageRawUrl } from '../api/client';
import {
    DeliveryStatusView,
    DmarcReportView,
    OriginalHeadersView,
    PartStructure,
    TEXT_BODY,
    partHasText,
    usePartLabel,
} from '../components/domain/MessageParts';
import { BounceKindBadge, ResponsibleBadge } from '../components/domain/StatusBadges';
import { Alert } from '../components/ui/Alert';
import { Card, CardHeader } from '../components/ui/Card';
import { CopyButton } from '../components/ui/CopyButton';
import { DateTime } from '../components/ui/DateTime';
import { DescriptionList } from '../components/ui/DescriptionList';
import { EmptyState } from '../components/ui/EmptyState';
import { ErrorState } from '../components/ui/ErrorState';
import { Icon } from '../components/ui/Icon';
import { PageContainer, PageHeader } from '../components/ui/PageHeader';
import { LoadingBlock } from '../components/ui/Spinner';
import { TabPanel, Tabs } from '../components/ui/Tabs';
import { useAsync } from '../hooks/useAsync';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { formatBytes } from '../utils/format';

/**
 * Tab keys: the headers, then one tab per entity with something to show in
 * MIME order (a text or HTML section, text-1 / html-2; any other part by its
 * index in parts, part-3), then the MIME structure.
 */
type BodyTab = 'headers' | 'structure' | `text-${number}` | `html-${number}` | `part-${number}`;

/** Renders one value of the parsed-message JSON: scalars inline, arrays as lines, objects as a nested list. */
function HeaderValue({ value }: { value: unknown }) {
    if (value === null || value === undefined || value === '') return <span className='text-muted'>-</span>;
    if (Array.isArray(value)) {
        if (value.length === 0) return <span className='text-muted'>-</span>;
        return (
            <ul className='flex flex-col gap-1'>
                {value.map((v, i) => (
                    <li key={i}>
                        <HeaderValue value={v} />
                    </li>
                ))}
            </ul>
        );
    }
    if (typeof value === 'object') {
        const entries = Object.entries(value as Record<string, unknown>).filter(
            ([, v]) => v !== null && v !== undefined && v !== ''
        );
        if (entries.length === 0) return <span className='text-muted'>-</span>;
        return (
            <dl className='rounded-md border border-line p-2'>
                {entries.map(([k, v]) => (
                    <div key={k} className='grid grid-cols-1 gap-x-3 py-0.5 sm:grid-cols-[10rem_1fr]'>
                        <dt className='text-muted'>{k}</dt>
                        <dd className='min-w-0'>
                            <HeaderValue value={v} />
                        </dd>
                    </div>
                ))}
            </dl>
        );
    }
    return <>{String(value)}</>;
}

const BUTTON_LINK =
    'inline-flex min-h-tap items-center justify-center gap-2 rounded-md border border-line bg-surface px-4 py-2 text-base font-medium text-ink transition-colors hover:bg-well focus:outline-none focus-visible:ring-2 focus-visible:ring-accent';

export function MailDetailPage() {
    const { t } = useTranslation();
    const { mailboxId = '', messageKey = '' } = useParams();
    const id = Number(mailboxId);
    const mailbox = useAsync(() => getMailbox(id), [id]);
    const detail = useAsync(() => getMessage(id, messageKey), [id, messageKey]);
    const partLabel = usePartLabel();
    // The chosen tab is remembered per message so that moving to another
    // mail starts from its default tab again.
    const [chosen, setChosen] = useState<{ key: string; tab: BodyTab } | null>(null);
    const tab = chosen?.key === messageKey ? chosen.tab : null;
    const setTab = (next: BodyTab) => setChosen({ key: messageKey, tab: next });
    useDocumentTitle(detail.data?.message.subject || t('page.mailDetail.title'));

    if (detail.loading) return <LoadingBlock />;
    if (detail.error || !detail.data) {
        return (
            <PageContainer>
                <ErrorState
                    message={t(detail.error?.key ?? 'system.internal', detail.error?.params)}
                    onRetry={() => void detail.reload()}
                />
            </PageContainer>
        );
    }

    const { message, bounce, bounces, text_sections, headers, parts } = detail.data;
    const partList = parts?.parts ?? [];
    // Every recipient block of the notice (older servers send only the first).
    const blocks = bounces && bounces.length > 0 ? bounces : bounce ? [bounce] : [];
    const headerEntries = Object.entries(headers ?? {}).filter(([, v]) => v !== null && v !== undefined && v !== '');
    // Text sections arrive in MIME order; blank ones are dropped so the numbering only counts visible text.
    const sections = (text_sections ?? []).filter(s => s.trim() !== '');
    // HTML sections are fetched per tab from the server (<key>-1.html, ..., html_count files).
    const htmlNumbers = Array.from({ length: Math.max(0, message.html_count) }, (_, i) => i + 1);
    const hasText = sections.length > 0;
    const hasHtml = htmlNumbers.length > 0;
    const textTab = (n: number) => ({
        key: `text-${n}` as const,
        label: sections.length === 1 ? t('page.mailDetail.tabText') : t('page.mailDetail.tabTextN', { index: n }),
        icon: 'notes',
    });
    const htmlTab = (n: number) => ({
        key: `html-${n}` as const,
        label: htmlNumbers.length === 1 ? t('page.mailDetail.tabHtml') : t('page.mailDetail.tabHtmlN', { index: n }),
        icon: 'code',
    });
    // Headers first, then every entity with something to show in MIME order:
    // the sections, the decoded machine-readable parts and any other part
    // that reads as text (attachments and the original's own parts
    // included). Only binary and blank parts get no tab; the structure tab
    // lists them all.
    const bodyTabs: { key: BodyTab; label: string; icon: string }[] = [
        { key: 'headers', label: t('page.mailDetail.tabHeaders'), icon: 'list' },
    ];
    const partTabs = new Map<number, BodyTab>();
    const shownText = new Set<number>();
    const shownHtml = new Set<number>();
    partList.forEach((p, i) => {
        let tab: { key: BodyTab; label: string; icon: string } | null = null;
        if (p.role === 'text' && p.section >= 1 && p.section <= sections.length) {
            tab = textTab(p.section);
            shownText.add(p.section);
        } else if (p.role === 'html' && p.section >= 1 && p.section <= htmlNumbers.length) {
            tab = htmlTab(p.section);
            shownHtml.add(p.section);
        } else if (p.role === 'delivery_status') {
            tab = { key: `part-${i}`, label: t('page.mailDetail.tabDeliveryStatus'), icon: 'fact_check' };
        } else if (p.role === 'original_message' || p.role === 'original_headers') {
            tab = { key: `part-${i}`, label: t('page.mailDetail.tabOriginal'), icon: 'forward_to_inbox' };
        } else if (p.role === 'dmarc_report') {
            tab = { key: `part-${i}`, label: t('page.mailDetail.tabDmarc'), icon: 'shield' };
        } else if (p.role !== 'multipart' && partHasText(p)) {
            tab = { key: `part-${i}`, label: partLabel(p), icon: 'attach_file' };
        }
        if (tab) {
            bodyTabs.push(tab);
            partTabs.set(i, tab.key);
        }
    });
    // Sections the structure does not name (a message the MIME parser could
    // not split keeps its raw body as one text section).
    sections.forEach((_, i) => {
        if (!shownText.has(i + 1)) bodyTabs.push(textTab(i + 1));
    });
    htmlNumbers.forEach(n => {
        if (!shownHtml.has(n)) bodyTabs.push(htmlTab(n));
    });
    if (partList.length > 0) {
        bodyTabs.push({ key: 'structure', label: t('page.mailDetail.tabStructure'), icon: 'account_tree' });
    }
    // The body is what a reader opens a mail for, so the first section is
    // selected by default, else the first part with something to show (a
    // DMARC report, an attachment), and the headers only when there is none.
    const firstPart = bodyTabs.find(b => b.key !== 'headers' && b.key !== 'structure');
    const defaultTab: BodyTab = hasText ? 'text-1' : hasHtml ? 'html-1' : (firstPart?.key ?? 'headers');
    const activeTab = tab !== null && bodyTabs.some(b => b.key === tab) ? tab : defaultTab;
    const bodySourceKey = message.body_source === 'text' ? 'text' : message.body_source === 'html' ? 'html' : 'none';

    return (
        <PageContainer wide>
            <PageHeader
                title={message.subject || t('field.mail.subjectNone')}
                crumbs={[
                    { label: t('layout.nav.mails'), to: '/mails' },
                    { label: mailbox.data?.address ?? '...', to: `/mails/${id}` },
                    { label: t('page.mailDetail.title') },
                ]}
                actions={
                    <>
                        <a href={messageRawUrl(id, messageKey)} download={`${messageKey}.eml`} className={BUTTON_LINK}>
                            <Icon name='download' className='text-[20px]' />
                            {t('action.mail.downloadRaw')}
                        </a>
                        {message.group_key && (
                            <Link
                                to={`/alerts/${id}/groups/${encodeURIComponent(message.group_key)}`}
                                className={BUTTON_LINK}
                            >
                                <Icon name='notifications' className='text-[20px]' />
                                {t('action.mail.openGroup')}
                            </Link>
                        )}
                    </>
                }
            />

            <div className='grid grid-cols-1 gap-6 lg:grid-cols-3'>
                <div className='flex flex-col gap-6 lg:col-span-2'>
                    <Card>
                        <DescriptionList
                            items={[
                                {
                                    label: t('field.mail.from'),
                                    value: (
                                        <span className='break-all'>
                                            {message.from_name && (
                                                <span className='font-medium'>{message.from_name} </span>
                                            )}
                                            {message.from_address}
                                        </span>
                                    ),
                                },
                                {
                                    label: t('field.mail.to'),
                                    value: (
                                        <span className='break-all'>
                                            {message.to_name && <span className='font-medium'>{message.to_name} </span>}
                                            {message.to_address || '-'}
                                        </span>
                                    ),
                                },
                                ...(message.date
                                    ? [
                                          { label: t('field.mail.date'), value: <DateTime value={message.date} /> },
                                          {
                                              label: t('field.mail.receivedAt'),
                                              value: <DateTime value={message.received_at} />,
                                          },
                                      ]
                                    : [
                                          {
                                              label: t('field.mail.receivedAt'),
                                              value: <DateTime value={message.received_at} />,
                                          },
                                      ]),
                                {
                                    label: t('field.mail.messageId'),
                                    value: (
                                        <span className='inline-flex max-w-full items-center gap-1'>
                                            <code className='truncate font-mono text-sm'>
                                                {message.message_id || '-'}
                                            </code>
                                            {message.message_id && <CopyButton text={message.message_id} />}
                                        </span>
                                    ),
                                    wide: true,
                                },
                                ...(message.folder
                                    ? [
                                          {
                                              label: t('field.common.folder'),
                                              value: `${message.folder} (UID ${message.uid})`,
                                          },
                                      ]
                                    : []),
                                ...(message.server_deleted_at
                                    ? [
                                          {
                                              label: t('field.mail.serverDeletedAt'),
                                              value: <DateTime value={message.server_deleted_at} />,
                                          },
                                      ]
                                    : []),
                                { label: t('field.mail.size'), value: formatBytes(message.size) },
                                {
                                    label: t('field.mail.kind'),
                                    value: (
                                        <span className='inline-flex flex-wrap items-center gap-2'>
                                            <BounceKindBadge kind={message.bounce_kind} isBounce={message.is_bounce} />
                                            {message.rule && (
                                                <span className='text-sm text-muted'>({message.rule})</span>
                                            )}
                                        </span>
                                    ),
                                },
                                {
                                    label: t('field.mail.key'),
                                    value: <code className='font-mono text-sm'>{message.message_key}</code>,
                                },
                            ]}
                        />
                    </Card>

                    <Card>
                        {!hasText && !hasHtml && (
                            <Alert tone='info' className='mb-4' title={t('page.mailDetail.noBody')}>
                                {t('page.mailDetail.noBodyHint')}
                            </Alert>
                        )}
                        <Tabs<BodyTab>
                            label={t('page.mailDetail.bodyTabs')}
                            value={activeTab}
                            onChange={setTab}
                            tabs={bodyTabs}
                        />
                        <TabPanel id='headers' active={activeTab === 'headers'}>
                            {headerEntries.length === 0 ? (
                                <EmptyState title={t('page.mailDetail.noHeaders')} />
                            ) : (
                                <dl className='divide-y divide-line'>
                                    {headerEntries.map(([name, value]) => (
                                        <div
                                            key={name}
                                            className='grid grid-cols-1 gap-1 py-2 sm:grid-cols-[12rem_1fr] sm:gap-4'
                                        >
                                            <dt className='break-all font-mono text-sm font-semibold text-muted'>
                                                {name}
                                            </dt>
                                            <dd className='min-w-0 break-all font-mono text-sm text-ink'>
                                                <HeaderValue value={value} />
                                            </dd>
                                        </div>
                                    ))}
                                </dl>
                            )}
                        </TabPanel>
                        {sections.map((section, i) => (
                            <TabPanel key={`text-${i + 1}`} id={`text-${i + 1}`} active={activeTab === `text-${i + 1}`}>
                                <pre className={TEXT_BODY}>{section}</pre>
                            </TabPanel>
                        ))}
                        {partList.map((p, i) =>
                            partTabs.get(i) !== `part-${i}` ? null : (
                                <TabPanel key={`part-${i}`} id={`part-${i}`} active={activeTab === `part-${i}`}>
                                    {p.role === 'delivery_status' && parts ? (
                                        <DeliveryStatusView parts={parts} part={p} />
                                    ) : (p.role === 'original_message' || p.role === 'original_headers') && parts ? (
                                        <OriginalHeadersView parts={parts} part={p} />
                                    ) : p.role === 'dmarc_report' ? (
                                        <DmarcReportView report={parts?.dmarc ?? null} part={p} />
                                    ) : (
                                        <pre className={TEXT_BODY}>{p.text}</pre>
                                    )}
                                </TabPanel>
                            )
                        )}
                        <TabPanel id='structure' active={activeTab === 'structure'}>
                            <PartStructure
                                parts={partList}
                                tabOf={i => partTabs.get(i) ?? null}
                                onOpen={key => setTab(key as BodyTab)}
                            />
                        </TabPanel>
                        {htmlNumbers.map(n => (
                            <TabPanel key={`html-${n}`} id={`html-${n}`} active={activeTab === `html-${n}`}>
                                <Alert tone='info' className='mb-3'>
                                    {t('page.mailDetail.htmlSandboxNote')}
                                </Alert>
                                <iframe
                                    src={messageHtmlUrl(id, messageKey, n)}
                                    sandbox=''
                                    referrerPolicy='no-referrer'
                                    title={
                                        htmlNumbers.length === 1
                                            ? t('page.mailDetail.tabHtml')
                                            : t('page.mailDetail.tabHtmlN', { index: n })
                                    }
                                    className='h-[70vh] w-full rounded-md border border-line bg-white'
                                />
                            </TabPanel>
                        ))}
                    </Card>
                </div>

                <aside>
                    <Card>
                        <CardHeader title={t('page.mailDetail.extract.title')} />
                        <p className='mb-3 text-sm text-muted'>
                            {t('field.bounce.bodySource')}:{' '}
                            <span className='text-ink'>{t(`value.bodySource.${bodySourceKey}`)}</span>
                        </p>
                        {blocks.length > 0 ? (
                            <div className='flex flex-col gap-4 divide-y divide-line'>
                                {blocks.map((b, i) => (
                                    <div key={i} className={i > 0 ? 'pt-4' : undefined}>
                                        <DescriptionList
                                            columns={1}
                                            items={[
                                                {
                                                    label: t('field.bounce.originalRecipient'),
                                                    value: (
                                                        <span className='break-all'>{b.original_recipient || '-'}</span>
                                                    ),
                                                },
                                                {
                                                    label: t('field.common.recipientDomain'),
                                                    value: b.recipient_domain || '-',
                                                },
                                                { label: t('field.bounce.action'), value: b.action || '-' },
                                                {
                                                    label: t('field.bounce.statusCode'),
                                                    value: `${b.status_code || '-'} / ${b.smtp_code || '-'}`,
                                                },
                                                {
                                                    label: t('field.group.responsible'),
                                                    value: <ResponsibleBadge responsible={b.responsible} />,
                                                },
                                                {
                                                    label: t('field.common.remoteMta'),
                                                    value: <span className='break-all'>{b.remote_mta || '-'}</span>,
                                                },
                                                { label: t('field.bounce.remoteIp'), value: b.remote_ip || '-' },
                                                {
                                                    label: t('field.bounce.diagnostic'),
                                                    value: (
                                                        <code className='block whitespace-pre-wrap break-words rounded-md bg-well p-2 font-mono text-sm'>
                                                            {b.diagnostic || '-'}
                                                        </code>
                                                    ),
                                                },
                                                // The fields of the message itself, once.
                                                ...(i > 0
                                                    ? []
                                                    : [
                                                          {
                                                              label: t('field.bounce.reportingMta'),
                                                              value: (
                                                                  <span className='break-all'>
                                                                      {b.reporting_mta || '-'}
                                                                  </span>
                                                              ),
                                                          },
                                                          {
                                                              label: t('field.bounce.originalSubject'),
                                                              value: (
                                                                  <span className='break-words'>
                                                                      {b.original_subject || '-'}
                                                                  </span>
                                                              ),
                                                          },
                                                          {
                                                              label: t('field.bounce.originalFrom'),
                                                              value: (
                                                                  <span className='break-all'>
                                                                      {b.original_from || '-'}
                                                                  </span>
                                                              ),
                                                          },
                                                          {
                                                              label: t('field.bounce.originalDate'),
                                                              value: <DateTime value={b.original_date} />,
                                                          },
                                                          {
                                                              label: t('field.bounce.originalMessageId'),
                                                              value: (
                                                                  <code className='break-all font-mono text-sm'>
                                                                      {b.original_message_id || '-'}
                                                                  </code>
                                                              ),
                                                          },
                                                      ]),
                                            ]}
                                        />
                                        {/* A recipient filed into another group than the first one links to it. */}
                                        {i > 0 && b.group_key && b.group_key !== message.group_key && (
                                            <Link
                                                to={`/alerts/${id}/groups/${encodeURIComponent(b.group_key)}`}
                                                className={`mt-3 ${BUTTON_LINK}`}
                                            >
                                                <Icon name='notifications' className='text-[20px]' />
                                                {t('action.mail.openGroup')}
                                            </Link>
                                        )}
                                    </div>
                                ))}
                            </div>
                        ) : (
                            <EmptyState
                                title={t('page.mailDetail.extract.none')}
                                description={message.is_bounce ? undefined : t('page.mailDetail.extract.notTarget')}
                            />
                        )}
                    </Card>
                </aside>
            </div>
        </PageContainer>
    );
}
