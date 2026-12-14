/*
 * Shared inside the patch core: byte helpers and the record log's hooks for
 * the delivery model. Not part of the component's public interface.
 *
 * SPDX-License-Identifier: GPL-3.0-or-later
 */
#pragma once

#include "medtrum.h"

static inline uint16_t medtrum_rd_u16(const uint8_t *p)
{
    return (uint16_t)(p[0] | (p[1] << 8));
}

static inline uint32_t medtrum_rd_u32(const uint8_t *p)
{
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

static inline void medtrum_wr_u16(uint8_t *p, uint16_t v)
{
    p[0] = (uint8_t)v;
    p[1] = (uint8_t)(v >> 8);
}

static inline void medtrum_wr_u32(uint8_t *p, uint32_t v)
{
    p[0] = (uint8_t)v;
    p[1] = (uint8_t)(v >> 8);
    p[2] = (uint8_t)(v >> 16);
    p[3] = (uint8_t)(v >> 24);
}

/* The 16-bit patch id the app checks every status and record against. */
static inline uint16_t medtrum_patch_id16(const medtrum_patch_t *p)
{
    return (uint16_t)(p->delivery.patch_id[0] | (p->delivery.patch_id[1] << 8));
}

/* ---- the record log's hooks (log.c) ------------------------------------ */

/* Starts a basal segment. */
void medtrum_seg_open(medtrum_patch_t *p, uint8_t type, uint16_t rate, uint32_t start);
/* Starts the segment the draw is delivering now: the temp basal while one
 * runs, the schedule otherwise. */
void medtrum_seg_open_current(medtrum_patch_t *p, uint32_t start);
/* Ends the open segment at `end` and writes its record. No-op when none is open. */
void medtrum_seg_close(medtrum_patch_t *p, uint32_t end, uint8_t reason);
/* A state the patch is about to enter: if it halts delivery, the open segment
 * ends now with that state's end reason. */
void medtrum_seg_halt(medtrum_patch_t *p, uint8_t new_state);
/* Delivery runs again without RESUME_PUMP (CLEAR_ALARM, the panel): starts the
 * segment the draw delivers, if the patch is active and none is open. Writes
 * no record: whether a real patch writes one here is not known (VERIFY). */
void medtrum_seg_resume(medtrum_patch_t *p, uint32_t start);
/* The end reason for a halted state. */
uint8_t medtrum_end_reason_for(uint8_t state);

/* A bolus record for the bolus that just ended. */
void medtrum_log_bolus(medtrum_patch_t *p, uint8_t cause);
/* An alarm record (type 3) at the patch's current time. */
void medtrum_log_alarm(medtrum_patch_t *p, uint16_t code);
/* A type-8 record at the patch's current time. */
void medtrum_log_auto3(medtrum_patch_t *p, uint16_t code);
/* Sets the patch clock and writes a time-sync record (every set, including
 * one that leaves the clock where it was). An open segment's start moves with
 * the clock, so no segment spans the change. */
void medtrum_set_clock(medtrum_patch_t *p, uint32_t t);

/* Notes a GET_RECORD request and its answer, for the control panel. */
void medtrum_reads_push(medtrum_patch_t *p, uint16_t index, uint16_t patch_id, uint16_t response_code,
                        uint8_t type);
