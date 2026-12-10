# Stops the TrueNAS VM when destroyed, before its devices are deleted (TrueNAS refuses to delete a
# running VM's device): through TrueNAS's API, with TRUENAS_ENDPOINT and TRUENAS_API_KEY as
# truenas/truenas reads them (TRUENAS_INSECURE_SKIP_VERIFY=1 for a self-signed certificate).
resource "stowage_truenas_vm_stop" "vm" {
  vm_id = truenas_vm.vm.id

  # Every device of the VM: a destroy runs this resource's first.
  depends_on = [truenas_vm_device.disk, truenas_vm_device.nic, truenas_vm_device.seed]
}

resource "truenas_vm_power" "vm" {
  vm_id   = truenas_vm.vm.id
  running = true

  depends_on = [stowage_truenas_vm_stop.vm]
}
