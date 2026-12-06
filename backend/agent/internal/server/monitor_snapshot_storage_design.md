# Monitor snapshot storage boundary

`PersistMonitorRunResults` owns the transaction and continues to write monitor
run items, run status, schedule state, and platform events as governance facts.
Resource snapshots are the derived `monitor_resource_snapshots` projection. The
new `monitorSnapshotStore` interface owns only insertion into that table and is
passed through the existing run-result and inspection-metric bridge path.

The boundary deliberately leaves metric extraction, retention queries, tenant
filters, serialization, and response shaping in their existing functions. The
package-local `insertMonitorResourceSnapshot` entrypoint remains for native
asset collectors, so this change can be reverted without changing those
callers. The focused equivalence test compares the existing entrypoint and the
extracted interface over every persisted snapshot column.
