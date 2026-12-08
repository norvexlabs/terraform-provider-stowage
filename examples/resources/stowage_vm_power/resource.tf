# The VM's power, on or off, kept by the release's installer on this machine: vmware/vsphere's
# vsphere_virtual_machine cannot power its VM off.
resource "stowage_vm_power" "vm" {
  ctl_path = stowage_vm_seed.vm.ctl_path
  platform = "vmware"
  vm       = vsphere_virtual_machine.vm.moid
  vm_uuid  = vsphere_virtual_machine.vm.id
  power    = var.power # "on" or "off"

  shutdown_timeout = "5m" # the guest's shutdown time, then the VM forced off (timeouts 1m longer)

  lifecycle {
    # vSphere's update of the VM powers it on: made again after any change of the VM, this
    # resource sets the power asked again.
    replace_triggered_by = [vsphere_virtual_machine.vm]
  }
}

resource "stowage_vm_install" "vm" {
  # …
  power = stowage_vm_power.vm.power # nothing reaches the VM while it is off

  depends_on = [stowage_vm_power.vm]
}
