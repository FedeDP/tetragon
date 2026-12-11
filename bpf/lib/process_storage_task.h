// SPDX-License-Identifier: (GPL-2.0-only OR BSD-2-Clause)
/* Copyright Authors of Tetragon */

#ifndef __PROCESS_STORAGE_TASK_H__
#define __PROCESS_STORAGE_TASK_H__

/* Task storage backed process maps and helpers, used when __TASK_STORAGE is
 * defined. Only to be included by process.h, see process_storage_hash.h for
 * the hash map variant, which must expose the same API.
 */

/* The hash execve_map is used unless EXECVE_MAP_TASK_STORAGE is set, get its
 * definition and helpers.
 */
#include "execve_map_hash.h"

/* When EXECVE_MAP_TASK_STORAGE is set, execve_map_ts is used instead: the
 * entry of a process lives on its thread group leader, so it is released by
 * the kernel together with the task, but it can only be reached through the
 * task itself, see execve_map_task_get(). The entry of the idle tasks (pid 0)
 * is kept in execve_map_kernel, as there is one idle task per cpu. Userspace
 * only loads the map in use, the verifier drops the code using the other one.
 */
#define EXECVE_MAP_TASK_STORAGE CONFIG(EXECVE_TASK_STORAGE)

struct {
	__uint(type, BPF_MAP_TYPE_TASK_STORAGE);
	__uint(map_flags, BPF_F_NO_PREALLOC);
	__type(key, int);
	__type(value, struct execve_map_value);
} execve_map_ts SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, struct execve_map_value);
} execve_map_kernel SEC(".maps");

/* Returns the execve_map entry of the process @task belongs to, the task
 * storage helpers need a BTF pointer to it.
 */
FUNC_INLINE struct execve_map_value *execve_map_task_get(struct task_struct *task)
{
	struct task_struct *leader;
	__u32 zero = 0;

	if (!task)
		return 0;
	if (!*_(&task->tgid))
		return map_lookup_elem(&execve_map_kernel, &zero);
	leader = *_(&task->group_leader);
	if (!leader)
		return 0;
	return task_storage_get(&execve_map_ts, leader, 0, 0);
}

/* Same as execve_map_task_get(), but it creates a zeroed entry if the process
 * has none.
 */
FUNC_INLINE struct execve_map_value *execve_map_task_get_init(struct task_struct *task)
{
	struct execve_map_value *event;
	struct task_struct *leader;

	event = execve_map_task_get(task);
	if (event || !task)
		return event;
	leader = *_(&task->group_leader);
	if (!leader)
		return 0;
	event = task_storage_get(&execve_map_ts, leader, 0, BPF_LOCAL_STORAGE_GET_F_CREATE);
	if (event) {
		STATS_INC(execve_map_stats, COUNT);
	} else {
		/* -ENOMEM or -EBUSY on recursion */
		STATS_INC(execve_map_stats, EUPDATE);
	}
	return event;
}

/* With task storage, only the entry of the current process can be looked up
 * by pid, there is no entry for any other pid.
 */
FUNC_INLINE struct task_struct *execve_map_current(__u32 pid)
{
	struct task_struct *task = (struct task_struct *)get_current_task_btf();

	if (*_(&task->tgid) != pid)
		return 0;
	return task;
}

/* The verifier drops the branch the rodata EXECVE_MAP_TASK_STORAGE value rules
 * out, so the hash map path stays as it is.
 */
FUNC_INLINE struct execve_map_value *execve_map_get(__u32 pid)
{
	if (!EXECVE_MAP_TASK_STORAGE)
		return execve_map_hash_get(pid);
	return execve_map_task_get_init(execve_map_current(pid));
}

FUNC_INLINE struct execve_map_value *execve_map_get_noinit(__u32 pid)
{
	if (!EXECVE_MAP_TASK_STORAGE)
		return execve_map_hash_get_noinit(pid);
	return execve_map_task_get(execve_map_current(pid));
}

/* Returns the task walks over the parents of the current process start from,
 * see execve_map_get_ancestor().
 */
FUNC_INLINE struct task_struct *execve_map_walk_start(void)
{
	if (!EXECVE_MAP_TASK_STORAGE)
		return 0;
	return (struct task_struct *)get_current_task_btf();
}

#define EXECVE_MAP_ANCESTOR_LOOP 4

/* Returns the entry of the process with the given pid, as found through the
 * pkey of another entry.
 *
 * With task storage the process is searched among *task and its ancestors,
 * and *task is moved to it so that a walk can continue from there. The pkey
 * of an entry is the nearest ancestor that had an entry when the process was
 * created (see __event_find_parent()), so the same number of levels is
 * searched. A process gets reparented only when its parent exits, which
 * deletes the parent entry, so the walk stops there as with the hash map.
 */
FUNC_INLINE struct execve_map_value *
execve_map_get_ancestor(struct task_struct **task, __u32 pid)
{
	struct task_struct *t = *task;
	__u32 zero = 0;
	int i;

	if (!EXECVE_MAP_TASK_STORAGE)
		return execve_map_hash_get_noinit(pid);

	if (!pid)
		return map_lookup_elem(&execve_map_kernel, &zero);
#pragma unroll
	for (i = 0; i <= EXECVE_MAP_ANCESTOR_LOOP; i++) {
		if (!t)
			return 0;
		if (*_(&t->tgid) == pid) {
			*task = t;
			return execve_map_task_get(t);
		}
		t = *_(&t->real_parent);
	}
	return 0;
}

FUNC_INLINE void execve_map_delete(__u32 pid)
{
	struct task_struct *task;
	long err;

	if (!EXECVE_MAP_TASK_STORAGE) {
		execve_map_hash_delete(pid);
		return;
	}

	task = execve_map_current(pid);
	if (task)
		task = *_(&task->group_leader);
	if (!task)
		return;
	err = task_storage_delete(&execve_map_ts, task);
	if (!err) {
		STATS_DEC(execve_map_stats, COUNT);
	} else {
		STATS_INC(execve_map_stats, EDELETE);
	}
}

/* With task storage the entry lives on the thread group leader task and it is
 * released by the kernel together with it, so no sizing or eviction is needed.
 */
struct {
	__uint(type, BPF_MAP_TYPE_TASK_STORAGE);
	__uint(map_flags, BPF_F_NO_PREALLOC);
	__type(key, int);
	__type(value, struct binary);
} tg_parents_bin SEC(".maps");

/* The entry is attached to the task running execve, which removes the need
 * for a key and lets the kernel release it when the task goes away.
 */
struct {
	__uint(type, BPF_MAP_TYPE_TASK_STORAGE);
	__uint(map_flags, BPF_F_NO_PREALLOC);
	__type(key, int);
	__type(value, struct execve_info);
} tg_execve_joined_info_map SEC(".maps");

FUNC_INLINE void execve_joined_info_map_set(__u64 tid, struct execve_info *info)
{
	struct task_struct *task = (struct task_struct *)get_current_task_btf();
	struct execve_info *value;

	value = task_storage_get(&tg_execve_joined_info_map, task, 0,
				 BPF_LOCAL_STORAGE_GET_F_CREATE);
	if (value) {
		__bpf_memcpy_builtin(value, info, sizeof(*value));
		STATS_INC(tg_execve_joined_info_map_stats, COUNT);
	} else {
		/* -ENOMEM or -EBUSY on recursion */
		STATS_INC(tg_execve_joined_info_map_stats, EUPDATE);
	}
}

/* Clear up some space for next threads */
FUNC_INLINE void execve_joined_info_map_clear(__u64 tid)
{
	struct task_struct *task = (struct task_struct *)get_current_task_btf();
	long err;

	err = task_storage_delete(&tg_execve_joined_info_map, task);
	if (!err)
		STATS_DEC(tg_execve_joined_info_map_stats, COUNT);
	else
		STATS_INC(tg_execve_joined_info_map_stats, EDELETE);
}

/* Returns the current task execve_info if found. A missing entry is perfectly
 * fine as it could mean we are not interested into storing more information
 * about this task.
 */
FUNC_INLINE struct execve_info *execve_joined_info_map_get(__u64 tid)
{
	struct task_struct *task = (struct task_struct *)get_current_task_btf();

	return task_storage_get(&tg_execve_joined_info_map, task, 0, 0);
}

/* tg_parents_bin entries are per process, so they are stored on the thread
 * group leader. Task storage can only be reached through the task itself,
 * hence only the current process is supported, for any other pid there is
 * no entry.
 */
FUNC_INLINE struct task_struct *parents_bin_task(__u32 pid)
{
	struct task_struct *task = (struct task_struct *)get_current_task_btf();

	/* Direct (CO-RE relocated) reads, the BTF pointer to the group leader
	 * is needed by the task storage helpers.
	 */
	if (*_(&task->tgid) != pid)
		return 0;
	return *_(&task->group_leader);
}

FUNC_INLINE struct binary *parents_bin_get(__u32 pid)
{
	struct task_struct *task = parents_bin_task(pid);

	if (!task)
		return 0;
	return task_storage_get(&tg_parents_bin, task, 0, 0);
}

FUNC_INLINE void parents_bin_update(__u32 pid, struct binary *bin)
{
	struct task_struct *task = parents_bin_task(pid);
	struct binary *value;

	if (!task)
		return;
	value = with_errmetrics_ptr(task_storage_get, &tg_parents_bin, task, 0,
				    BPF_LOCAL_STORAGE_GET_F_CREATE);
	if (value)
		__bpf_memcpy_builtin(value, bin, sizeof(*value));
}

FUNC_INLINE void parents_bin_delete(__u32 pid)
{
	struct task_struct *task = parents_bin_task(pid);

	if (task)
		task_storage_delete(&tg_parents_bin, task);
}

#endif // __PROCESS_STORAGE_TASK_H__
