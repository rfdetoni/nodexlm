// SPDX-License-Identifier: AGPL-3.0-only
// Only the optional relay executor is affected. Never alter affinity of GGML
// compute threads or exceed the cpuset assigned by Android.
#[cfg(any(target_os = "android", test))]
fn lowest_capacity(cores: &[(usize, u64)]) -> Vec<usize> {
    let Some(min) = cores.iter().map(|(_, value)| *value).min() else { return vec![] };
    let max = cores.iter().map(|(_, value)| *value).max().unwrap_or(min);
    if min == 0 || min == max { return vec![]; }
    cores.iter().filter_map(|(cpu, value)| (*value == min).then_some(*cpu)).collect()
}

// Read Linux scheduler capacities only for CPUs available to this process.
// Android may hide sysfs or use symmetric cores; neither is a calibration.
#[cfg(target_os = "android")]
fn allowed_capacities() -> Option<Vec<(usize, u64)>> {
    unsafe {
        let mut allowed: libc::cpu_set_t = std::mem::zeroed();
        if libc::sched_getaffinity(0, std::mem::size_of_val(&allowed), &mut allowed) != 0 { return None; }
        (0..libc::CPU_SETSIZE as usize).filter(|&cpu| libc::CPU_ISSET(cpu, &allowed)).map(|cpu| {
            let path = format!("/sys/devices/system/cpu/cpu{cpu}/cpu_capacity");
            let cap = std::fs::read_to_string(path).ok()?.trim().parse::<u64>().ok()?;
            (1..=1_000_000).contains(&cap).then_some((cpu, cap))
        }).collect()
    }
}

#[cfg(any(target_os = "android", test))]
fn thread_count(logical: usize, cores: &[(usize,u64)]) -> usize {
    let n = logical.max(1).min(if cores.is_empty() { logical.max(1) } else { cores.len() });
    let fallback = (n / 2).clamp(1,8);
    let Some(peak) = cores.iter().map(|&(_,cap)|cap).max() else { return fallback };
    let fast = cores.iter().filter(|&&(_,cap)|cap * 100 >= peak * 80).count();
    if fast == 0 || fast == cores.len() { fallback } else { fast.min(n).clamp(1,8) }
}

// Thread count only: do not pin compute or Vulkan driver threads. Explicit
// thread settings override this topology-based default.
pub fn recommended_threads(logical: i32) -> i32 {
    #[cfg(target_os = "android")]
    { thread_count(logical.max(1) as usize, &allowed_capacities().unwrap_or_default()) as i32 }
    #[cfg(not(target_os = "android"))]
    { (logical/2).clamp(1,8) }
}

#[cfg(target_os = "android")]
pub fn prefer_efficient() {
    let Some(cores) = allowed_capacities() else { return };
    let selected = lowest_capacity(&cores);
    if selected.is_empty() { return; }
    unsafe {
        let mut mask: libc::cpu_set_t = std::mem::zeroed();
        for cpu in selected { libc::CPU_SET(cpu, &mut mask); }
        // Best effort. Some OEM kernels forbid this; default scheduling is safe.
        let _ = libc::sched_setaffinity(0, std::mem::size_of_val(&mask), &mask);
    }
}
#[cfg(not(target_os = "android"))]
pub fn prefer_efficient() {}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn cpu_threads_respect_effective_cpuset_and_homogeneous_fallback() {
        assert_eq!(thread_count(8, &[(0,400), (2,500), (5,950), (7,1000)]), 2);
        assert_eq!(thread_count(1, &[(5,950),(7,1000)]), 1);
        assert_eq!(thread_count(8, &[(1,512),(3,512)]), 1);
        assert_eq!(thread_count(32, &[]), 8);
    }
    #[test]
    fn only_select_measured_heterogeneous_cores() {
        assert_eq!(lowest_capacity(&[(1, 512), (3, 1024), (5, 512)]), vec![1, 5]);
        assert!(lowest_capacity(&[(0, 1024), (1, 1024)]).is_empty());
        assert!(lowest_capacity(&[(0, 0), (1, 1024)]).is_empty());
        assert!(lowest_capacity(&[]).is_empty());
    }
}
