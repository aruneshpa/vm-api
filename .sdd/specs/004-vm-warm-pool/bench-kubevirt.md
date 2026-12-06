# Phase 0 benchmark: KubeVirt power round trip (SC-5)

| | |
|---|---|
| Date | 2026-12-05 |
| Tool | `controller/hack/bench/powerbench` (T002) |
| Cluster | kind `vmapi-kubevirt`, one node, Kubernetes v1.34.11, on Podman (applehv, 5 vCPU, 7.6 GiB) |
| KubeVirt | v1.10.0 with `useEmulation: true` (software TCG; arm64 guest on an M-series Mac; no `/dev/kvm`) |
| Provider | `vm-api-provider-kubevirt` as deployed on the cluster, with the in-process core including A5 |
| Guest | Fedora, 1 vCPU, UEFI, pod network only, 8 GiB boot disk |
| Method | 20 round trips per size (`PoweredOn` → `Suspended` → `PoweredOn`), with a 3 s settle between operations. Each duration is measured from the moment just before the `spec.powerState` merge patch is sent, and is taken from a watch event. |

## Results

**2 GiB guest**

| Operation | Hop | n | p50 | p90 | p99 | max |
|---|---|---|---|---|---|---|
| suspend | ack | 20 | 7ms | 10ms | 16ms | 16ms |
| suspend | platform (VMI `Paused`) | 20 | 73ms | 99ms | 138ms | 138ms |
| suspend | provider status | 20 | 113ms | 141ms | 201ms | 201ms |
| suspend | generic status | 20 | 124ms | 152ms | 220ms | 220ms |
| resume | ack | 20 | 7ms | 15ms | 22ms | 22ms |
| resume | platform | 20 | 73ms | 89ms | 120ms | 120ms |
| resume | provider status | 20 | 120ms | 157ms | 176ms | 176ms |
| resume | generic status | 20 | 135ms | 170ms | 185ms | 185ms |

**3 GiB guest**

| Operation | Hop | n | p50 | p90 | p99 | max |
|---|---|---|---|---|---|---|
| suspend | ack | 20 | 7ms | 8ms | 13ms | 13ms |
| suspend | platform | 20 | 62ms | 81ms | 147ms | 147ms |
| suspend | provider status | 20 | 102ms | 134ms | 221ms | 221ms |
| suspend | generic status | 20 | 110ms | 144ms | 238ms | 238ms |
| resume | ack | 20 | 8ms | 13ms | 20ms | 20ms |
| resume | platform | 20 | 72ms | 86ms | 177ms | 177ms |
| resume | provider status | 20 | 120ms | 209ms | 257ms | 257ms |
| resume | generic status | 20 | 133ms | 222ms | 272ms | 272ms |

## Reading

- **A generic power change, end to end, takes about 110–135 ms (p50) and under 275 ms (p99).** This holds even under software emulation. Hardware virtualization would not shorten the platform step much, because pause and unpause don't run guest code.
- **Hop attribution, p50:**
  - The API server acknowledges the patch in about 7 ms.
  - About 65 ms later the provider has reacted to the generic VM watch and KubeVirt has (un)paused the VMI. That includes virt-handler.
  - The provider publishes its status about 40 ms after that.
  - The core's A5 watch mirrors it onto the generic VM about 10–15 ms later.
- **Memory size has no measurable effect.** The 2 GiB and 3 GiB distributions overlap. As the design expected (D2, R4.4), KubeVirt's `Suspended` is a pause: memory stays resident, and nothing is written or restored. A pool on KubeVirt saves **CPU only**. The benchmark confirms the latency side of the D2 trade-off: resume is fast because memory was never freed.
- **The claim layer has a budget.** The claim controller adds one watch hop before this path and one after it. SC-2's 500 ms p95 gate for suspend and resume, which includes the core's mirror, is consistent with a measured platform-plus-provider p99 of about 275 ms.
- **The provider's backoff gate (R4.10) was not triggered.** All 80 operations succeeded. A failed pause or unpause would hold *all* further power operations on that machine for 30 s or longer, growing each time. That is why the claim surfaces the VM's `UpToDate` message (FR-4.6).

## Not measured

- Platforms where suspend frees memory (vSphere, GCE, EC2). Their resume time is expected to scale with RAM (§7.2), and this table does not apply to them.
- Larger guests. The Podman machine has 7.6 GiB, so 3 GiB was the largest guest that fit next to KubeVirt and CDI.
- The claim path itself. It is re-measured through claims in T064.
