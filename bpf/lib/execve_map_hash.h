// SPDX-License-Identifier: (GPL-2.0-only OR BSD-2-Clause)
/* Copyright Authors of Tetragon */

#ifndef __EXECVE_MAP_HASH_H__
#define __EXECVE_MAP_HASH_H__

/* Hash map backed execve_map and its execve_map_hash_*() helpers. Only to be
 * included by the storage headers, process_storage_hash.h and
 * process_storage_task.h, which build the execve_map_*() API on top of them.
 */

/* The execve_map holds an entry per process, keyed by its pid. */
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, struct execve_map_value);
} execve_map SEC(".maps");

// execve_map_hash_get will look up if pid exists and return it if it does. If
// it does not, it will create a new one and return it.
FUNC_INLINE struct execve_map_value *execve_map_hash_get(__u32 pid)
{
	struct execve_map_value *event;

	event = map_lookup_elem(&execve_map, &pid);
	if (!event) {
		struct execve_map_value *value;
		int err, zero = MAP_STATS_COUNT;

		value = map_lookup_elem(&execve_val, &zero);
		if (!value)
			return 0;

		__bpf_memset_builtin(value, 0, sizeof(struct execve_map_value));
		err = map_update_elem(&execve_map, &pid, value, 0);
		if (!err) {
			STATS_INC(execve_map_stats, COUNT);
		} else {
			STATS_INC(execve_map_stats, EUPDATE);
		}
		event = map_lookup_elem(&execve_map, &pid);
	}
	return event;
}

FUNC_INLINE struct execve_map_value *execve_map_hash_get_noinit(__u32 pid)
{
	return map_lookup_elem(&execve_map, &pid);
}

FUNC_INLINE void execve_map_hash_delete(__u32 pid)
{
	int err = map_delete_elem(&execve_map, &pid);

	if (!err) {
		STATS_DEC(execve_map_stats, COUNT);
	} else {
		STATS_INC(execve_map_stats, EDELETE);
	}
}

#endif // __EXECVE_MAP_HASH_H__
