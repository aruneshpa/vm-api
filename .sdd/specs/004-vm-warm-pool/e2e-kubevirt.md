# 004 e2e on KubeVirt (T063)

| | |
|---|---|
| Date | 2026-12-05 |
| Cluster | kind `vmapi-kubevirt` (Podman, arm64, one node, 7.5 GiB), KubeVirt under TCG emulation |
| Provider | `vm-api-provider-kubevirt` branch `features/warm-pool`, hosting the core through `controllers.AddAll` with `--leader-elect` |
| Guest | Fedora DataSource, 1 vCPU, 2 GiB, 8 GiB boot disk, UEFI |
| Scripts | provider repo `hack/e2e/warmpool/{pool.yaml,run.sh,idle.sh}` |

## Results

| Story | What was checked | Result |
|---|---|---|
| US1 fill | Pool `replicas: 1, warmState: Suspended` stamps `agents-xxxxx` VM and `KubeVirtMachine`, the core adopts it, it boots and is paused. `Ready=True`, `SuspendSupported=True/Declared`. | Pass, 42 s from apply to 1/1 suspended |
| US2 warm claim | The claim binds the suspended member (`Bound=True/Warm`), resumes it, and reports `Ready=True` with the guest address. The pool stamps a replacement. | Pass, 605 ms from apply to `Running` |
| US3 suspend | `operatingMode: Suspended` sets `spec.powerState: Suspended`; the claim reaches `Suspended=True/Requested`; VMI `Paused=True`. | Pass, 425 / 865 / 1421 ms |
| US4 resume | `operatingMode: Running`; `Ready=True` after observed `PoweredOn` with addresses. | Pass, 565 / 580 / 680 ms |
| US5 idle | `idle.timeout: 30s`, no renewals: `operatingMode` becomes `Suspended` 30 s later with `IdleTimeout`, VMI paused. A Lease renewal alone does not resume. `Running` resumes and bumps `renewTime`. | Pass |
| US7 empty pool | `replicas: 0`: the claim cold-starts under its write-ahead name (`Bound=True/ColdStart`). | Pass, 26 s to `Running` (a full boot under TCG) |
| US7 pool deletion | Deleting the pool leaves the bound claim `Running`; a new claim reports `Bound=False/PoolNotFound`. | Pass |
| FR-4.10 | Deleting a claim holds it until its VM, `KubeVirtMachine`, and KubeVirt VM are gone; GC removes the Lease. | Pass, 22 s |

## Notes

- The timings come from `kubectl` polling at 50 ms, which adds about
  100–200 ms of process start-up per sample. They show the path works end to
  end, but they are not the SC-2 measurement: that is T053 (envtest) and
  T064 (a watch-based client on this cluster). The slow suspend 3 overlapped
  with the refill member booting under TCG on the same single node.
- `kind load image-archive` failed on this Podman setup ("failed to detect
  containerd snapshotter"). The image was imported with
  `podman cp` and `ctr -n k8s.io images import` instead.
- Not yet checked: SSH into the guest after a resume (T063 asks for it).
  The address is reported and the VMI unpauses, but the guest was not logged
  into.

## Found during the run

- The pool's short name `vmpool` collided with KubeVirt's
  `VirtualMachinePool` (`pool.kubevirt.io`), so `kubectl get vmpool`
  resolved to KubeVirt's kind. Renamed to `vmwp` (FR-2).
