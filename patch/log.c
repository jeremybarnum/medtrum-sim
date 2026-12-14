/*
 * The patch's record log: what a real patch writes, and when, so that an app
 * reading the history (GET_RECORD) sees the doses the simulator delivered.
 *
 * The record layouts are Rockit's pump-medtrum parser (record.rs), which
 * takes them from a real patch on the bench (October 2026) where it can and
 * from AAPS's GetRecordPacket.kt otherwise. The moments a record is written
 * follow the same bench runs. What is not confirmed on a real patch is marked
 * VERIFY here and in medtrum.h.
 *
 * Basal segments are written when they END, so the log is in write order, not
 * time order: a segment that started before a bolus can come after it.
 *
 * The simulator does not change the scheduled rate at a schedule boundary
 * (the rate is taken when the profile is set or the patch activated), so a
 * scheduled segment has one rate and is never split at a boundary. If the
 * draw ever follows the schedule, that is where a segment would end with
 * MEDTRUM_END_SUCCESS and a new one begin; whether a real patch splits there
 * is not known.
 *
 * SPDX-License-Identifier: GPL-3.0-or-later
 */
#include <string.h>

#include "patch_internal.h"

/* ---- the ring ---------------------------------------------------------- */

static medtrum_rec_t *ring(medtrum_log_t *l)
{
    return l->ext != NULL ? l->ext : l->small;
}

static const medtrum_rec_t *ring_c(const medtrum_log_t *l)
{
    return l->ext != NULL ? l->ext : l->small;
}

uint16_t medtrum_log_capacity(const medtrum_patch_t *p)
{
    return p->log.ext != NULL ? p->log.ext_cap : MEDTRUM_LOG_SMALL;
}

void medtrum_log_attach(medtrum_patch_t *p, medtrum_rec_t *storage, uint16_t cap)
{
    medtrum_log_t *l = &p->log;
    l->ext = cap > 0 ? storage : NULL;
    l->ext_cap = l->ext != NULL ? cap : 0;
    l->count = 0;
    l->head = 0;
    l->first_seq = 1;
}

void medtrum_log_append(medtrum_patch_t *p, const medtrum_rec_t *r)
{
    uint16_t id = medtrum_patch_id16(p);
    if (id == 0) {
        return; /* no patch: nothing to write to */
    }
    medtrum_log_t *l = &p->log;
    if (l->patch_id != id) {
        /* A new patch: its log starts at #1. */
        l->patch_id = id;
        l->first_seq = 1;
        l->count = 0;
        l->head = 0;
    }
    uint16_t cap = medtrum_log_capacity(p);
    if (l->count == cap) {
        /* Full: the oldest record goes, the newest are kept. */
        l->head = (uint16_t)((l->head + 1) % cap);
        l->first_seq++;
        l->count--;
    }
    ring(l)[(l->head + l->count) % cap] = *r;
    l->count++;
    uint16_t newest = (uint16_t)(l->first_seq + l->count - 1);
    p->delivery.storage_sequence = newest;
    p->status.storage_sequence = newest;
    p->status.storage_patch_id = id;
}

uint16_t medtrum_log_newest(const medtrum_patch_t *p)
{
    const medtrum_log_t *l = &p->log;
    if (l->count == 0 || l->patch_id != medtrum_patch_id16(p)) {
        return 0;
    }
    return (uint16_t)(l->first_seq + l->count - 1);
}

uint16_t medtrum_log_oldest(const medtrum_patch_t *p)
{
    return medtrum_log_newest(p) == 0 ? 0 : p->log.first_seq;
}

const medtrum_rec_t *medtrum_log_get(const medtrum_patch_t *p, uint16_t seq)
{
    const medtrum_log_t *l = &p->log;
    if (medtrum_log_newest(p) == 0 || seq < l->first_seq || seq - l->first_seq >= l->count) {
        return NULL;
    }
    return &ring_c(l)[(l->head + (seq - l->first_seq)) % medtrum_log_capacity(p)];
}

void medtrum_log_restore(medtrum_patch_t *p, uint16_t patch_id, uint16_t first_seq, const medtrum_rec_t *recs,
                         uint16_t n)
{
    medtrum_log_t *l = &p->log;
    uint16_t cap = medtrum_log_capacity(p);
    if (n > cap) {
        /* A small log keeps the newest of what was saved. */
        recs += n - cap;
        first_seq = (uint16_t)(first_seq + (n - cap));
        n = cap;
    }
    l->patch_id = patch_id;
    l->first_seq = first_seq;
    l->head = 0;
    l->count = n;
    memcpy(ring(l), recs, (size_t)n * sizeof *recs);
}

/* ---- the wire layout ---------------------------------------------------- */

/* Data bytes per type, before the 5 trailing ones: a bolus answer has 33 data
 * bytes on a real patch and a basal one 21. */
static size_t data_len(uint8_t type)
{
    switch (type) {
    case MEDTRUM_REC_BOLUS:
        return 28;
    case MEDTRUM_REC_BASAL:
    case MEDTRUM_REC_ALARM:
    case MEDTRUM_REC_TIME_SYNC:
        return 16;
    default:
        return 8; /* auto3, TDD */
    }
}

size_t medtrum_log_encode(const medtrum_patch_t *p, uint16_t seq, const medtrum_rec_t *r, uint8_t *out,
                          size_t cap)
{
    size_t n = 12 + data_len(r->type) + 5;
    if (cap < n) {
        return 0;
    }
    memset(out, 0, n);
    out[0] = 0xAA; /* a valid record */
    out[2] = r->type;
    memcpy(out + 4, p->sn, 4); /* the serial: read past, never kept */
    medtrum_wr_u16(out + 8, p->log.patch_id);
    medtrum_wr_u16(out + 10, seq);
    uint8_t *d = out + 12;
    switch (r->type) {
    case MEDTRUM_REC_BOLUS:
        d[0] = r->a; /* low nibble: 1 normal */
        d[1] = r->b; /* cause */
        medtrum_wr_u32(d + 4, r->t0);
        medtrum_wr_u16(d + 8, r->v0);  /* requested */
        medtrum_wr_u16(d + 10, r->v1); /* delivered */
        /* 12-17: the extended part, none here */
        break;
    case MEDTRUM_REC_BASAL:
        medtrum_wr_u32(d, r->t0);
        medtrum_wr_u32(d + 4, r->t1);
        d[8] = r->a; /* basal type */
        d[9] = r->b; /* end reason */
        medtrum_wr_u16(d + 10, r->v0);
        medtrum_wr_u16(d + 12, r->v1);
        /* 14-15: percent, for a relative temp basal only */
        break;
    case MEDTRUM_REC_ALARM:
        medtrum_wr_u32(d, r->t0);
        medtrum_wr_u32(d + 4, r->t1);
        medtrum_wr_u16(d + 8, r->v0);
        /* Not read; what a real patch's suspend record had there (bench). */
        medtrum_wr_u16(d + 10, 0xFFFF);
        medtrum_wr_u16(d + 12, 5);
        medtrum_wr_u16(d + 14, 34);
        break;
    case MEDTRUM_REC_TIME_SYNC:
        medtrum_wr_u32(d, r->t0);
        medtrum_wr_u32(d + 4, r->t1);
        break;
    case MEDTRUM_REC_AUTO3:
        medtrum_wr_u16(d, r->v0);
        medtrum_wr_u16(d + 2, 0xFFFF);
        medtrum_wr_u32(d + 4, r->t1);
        break;
    default:
        break;
    }
    return n;
}

/* ---- basal segments ----------------------------------------------------- */

void medtrum_seg_open(medtrum_patch_t *p, uint8_t type, uint16_t rate, uint32_t start)
{
    medtrum_delivery_t *d = &p->delivery;
    d->seg_open = true;
    d->seg_type = type;
    d->seg_rate = rate;
    d->seg_start = start;
    d->seg_delivered = 0;
}

void medtrum_seg_open_current(medtrum_patch_t *p, uint32_t start)
{
    if (p->delivery.temp_end != 0) {
        medtrum_seg_open(p, MEDTRUM_BASAL_ABSOLUTE_TEMP, p->delivery.temp_rate, start);
    } else {
        medtrum_seg_open(p, MEDTRUM_BASAL_STANDARD, p->delivery.scheduled_rate, start);
    }
}

void medtrum_seg_close(medtrum_patch_t *p, uint32_t end, uint8_t reason)
{
    medtrum_delivery_t *d = &p->delivery;
    if (!d->seg_open) {
        return;
    }
    d->seg_open = false;
    medtrum_rec_t r = {
        .type = MEDTRUM_REC_BASAL,
        .a = d->seg_type,
        .b = reason,
        .t0 = d->seg_start,
        .t1 = end,
        .v0 = d->seg_rate,
        .v1 = (uint16_t)(d->seg_delivered > 0xFFFF ? 0xFFFF : d->seg_delivered),
    };
    medtrum_log_append(p, &r);
}

uint8_t medtrum_end_reason_for(uint8_t state)
{
    switch (state) {
    case MEDTRUM_STATE_LOW_BG_SUSPENDED:
        return MEDTRUM_END_LOW_GLUCOSE;
    case MEDTRUM_STATE_LOW_BG_SUSPENDED2:
        return MEDTRUM_END_PREDICT_LOW;
    case MEDTRUM_STATE_AUTO_SUSPENDED:
        return MEDTRUM_END_AUTO;
    case MEDTRUM_STATE_HOURLY_MAX_SUSPENDED:
        return MEDTRUM_END_HOURLY_MAX;
    case MEDTRUM_STATE_DAILY_MAX_SUSPENDED:
        return MEDTRUM_END_DAILY_MAX;
    case MEDTRUM_STATE_SUSPENDED:
        return MEDTRUM_END_SUSPEND_MANUAL;
    case MEDTRUM_STATE_PAUSED:
        return MEDTRUM_END_PAUSE;
    case MEDTRUM_STATE_OCCLUSION:
        return MEDTRUM_END_OCCLUSION;
    case MEDTRUM_STATE_EXPIRED:
        return MEDTRUM_END_EXPIRED;
    case MEDTRUM_STATE_RESERVOIR_EMPTY:
        return MEDTRUM_END_EMPTY;
    case MEDTRUM_STATE_PATCH_FAULT:
        return MEDTRUM_END_PATCH_FAULT;
    case MEDTRUM_STATE_PATCH_FAULT2:
        return MEDTRUM_END_PATCH_FAULT2;
    case MEDTRUM_STATE_BASE_FAULT:
        return MEDTRUM_END_BASE_FAULT;
    case MEDTRUM_STATE_BATTERY_OUT:
        return MEDTRUM_END_BATTERY_OUT;
    default:
        return MEDTRUM_END_STOP;
    }
}

void medtrum_seg_halt(medtrum_patch_t *p, uint8_t new_state)
{
    /* A max-limit halt writes no alarm record after its segment: VERIFY. */
    if (medtrum_state_is_delivery_halted(new_state)) {
        medtrum_seg_close(p, p->delivery.patch_time, medtrum_end_reason_for(new_state));
    }
}

void medtrum_seg_resume(medtrum_patch_t *p, uint32_t start)
{
    uint8_t st = p->status.state;
    if (!p->delivery.seg_open && (st == MEDTRUM_STATE_ACTIVE || st == MEDTRUM_STATE_ACTIVE_ALT)) {
        medtrum_seg_open_current(p, start);
    }
}

/* ---- other records ------------------------------------------------------ */

void medtrum_log_bolus(medtrum_patch_t *p, uint8_t cause)
{
    medtrum_rec_t r = {
        .type = MEDTRUM_REC_BOLUS,
        .a = (uint8_t)(p->status.bolus_type & 0x0F),
        .b = cause,
        .t0 = p->delivery.bolus_start,
        .v0 = p->delivery.bolus_total,
        .v1 = p->status.bolus_delivered,
    };
    medtrum_log_append(p, &r);
}

void medtrum_log_alarm(medtrum_patch_t *p, uint16_t code)
{
    medtrum_rec_t r = {
        .type = MEDTRUM_REC_ALARM,
        .t0 = p->delivery.patch_time - p->delivery.patch_start, /* a seconds count near the patch age */
        .t1 = p->delivery.patch_time,
        .v0 = code,
    };
    medtrum_log_append(p, &r);
}

void medtrum_log_auto3(medtrum_patch_t *p, uint16_t code)
{
    medtrum_rec_t r = {.type = MEDTRUM_REC_AUTO3, .t1 = p->delivery.patch_time, .v0 = code};
    medtrum_log_append(p, &r);
}

void medtrum_set_clock(medtrum_patch_t *p, uint32_t t)
{
    uint32_t before = p->delivery.patch_time;
    if (p->delivery.seg_open) {
        /* Unsigned arithmetic: the shift is (t - before) either way. */
        p->delivery.seg_start = p->delivery.seg_start + (t - before);
    }
    p->delivery.patch_time = t;
    medtrum_rec_t r = {.type = MEDTRUM_REC_TIME_SYNC, .t0 = before, .t1 = t};
    medtrum_log_append(p, &r);
}

/* ---- reads -------------------------------------------------------------- */

void medtrum_reads_push(medtrum_patch_t *p, uint16_t index, uint16_t patch_id, uint16_t response_code,
                        uint8_t type)
{
    medtrum_reads_t *rs = &p->reads;
    rs->entries[rs->next] = (medtrum_read_t){
        .patch_time = p->delivery.patch_time,
        .index = index,
        .patch_id = patch_id,
        .response_code = response_code,
        .type = type,
    };
    rs->next = (uint16_t)((rs->next + 1) % MEDTRUM_READS_CAP);
    if (rs->count < MEDTRUM_READS_CAP) {
        rs->count++;
    }
    rs->total++;
}

const medtrum_read_t *medtrum_reads_get(const medtrum_patch_t *p, uint16_t i)
{
    const medtrum_reads_t *rs = &p->reads;
    if (i >= rs->count) {
        return NULL;
    }
    return &rs->entries[(rs->next + MEDTRUM_READS_CAP - 1 - i) % MEDTRUM_READS_CAP];
}
