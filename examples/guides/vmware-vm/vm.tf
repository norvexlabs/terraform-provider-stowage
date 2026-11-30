# One vSphere VM of the release: deployed from the release's OVA, its disk grown to disk_gib, and its
# NoCloud seed uploaded to the datastore and on the CD-ROM.

data "vsphere_datacenter" "dc" {
  name = var.datacenter
}

data "vsphere_compute_cluster" "cluster" {
  name          = var.cluster
  datacenter_id = data.vsphere_datacenter.dc.id
}

data "vsphere_datastore" "ds" {
  name          = var.datastore
  datacenter_id = data.vsphere_datacenter.dc.id
}

data "vsphere_host" "host" {
  name          = var.esxi_host
  datacenter_id = data.vsphere_datacenter.dc.id
}

locals {
  # Each NIC's network: nic_networks' for its role (known at plan, as a data source's key), else
  # var.network.
  vm_nics = [for n in local.nics : {
    mac    = n.mac
    attach = lookup(var.nic_networks, n.role, var.network)
  }]
}

data "vsphere_network" "nic" {
  for_each      = toset([for n in local.vm_nics : n.attach])
  name          = each.value
  datacenter_id = data.vsphere_datacenter.dc.id
}

resource "vsphere_file" "seed" {
  datacenter         = var.datacenter
  datastore          = var.datastore
  source_file        = local.seed_iso
  destination_file   = "stowage/${var.name}-seed-${substr(local.seed_sha256, 0, 12)}.iso"
  create_directories = true

  lifecycle {
    # The ISO's path on the machine applying is ignored (another machine's, or cache directory's,
    # differs for the same ISO); its digest replaces the file instead, the new one uploaded before
    # the old one, which the VM's CD-ROM holds until it is moved to the new, is deleted (a change
    # of destination_file alone would rename the old ISO on the datastore, not upload the new).
    ignore_changes        = [source_file]
    replace_triggered_by  = [terraform_data.seed_iso]
    create_before_destroy = true
  }
}

# The seed ISO's digest: a new one replaces vsphere_file.seed.
resource "terraform_data" "seed_iso" {
  input = local.seed_sha256
}

locals {
  # What the release's OVA declares (Stowage's OVF descriptor): its guest type and the SATA
  # controller its disk is on, which the VM keeps (the provider's defaults, otherGuest64 and a SCSI
  # disk, would change the one and leave the OVA's disk unmanaged beside a blank one). Written here,
  # not read off the OVA (vsphere_ovf_vm_template), which would need the OVA on the machine running
  # every later plan.
  ova_guest_id         = "other4xLinux64Guest"
  ova_sata_controllers = 1
}

resource "vsphere_virtual_machine" "vm" {
  name             = var.name
  datacenter_id    = data.vsphere_datacenter.dc.id
  annotation       = var.description
  folder           = var.folder == "" ? null : var.folder
  resource_pool_id = data.vsphere_compute_cluster.cluster.resource_pool_id
  datastore_id     = data.vsphere_datastore.ds.id
  host_system_id   = data.vsphere_host.host.id
  num_cpus         = local.cpus
  memory           = local.memory_mib
  firmware         = "efi"
  guest_id         = local.ova_guest_id

  sata_controller_count = local.ova_sata_controllers

  # The VM runs VMware tools (open-vm-tools), but its address is not waited for here:
  # stowage_vm_install waits for its first boot over SSH.
  wait_for_guest_net_timeout = 0
  wait_for_guest_ip_timeout  = 0

  ovf_deploy {
    local_ovf_path    = local.image
    disk_provisioning = "thin"
    ovf_network_map = {
      "VM Network" = data.vsphere_network.nic[local.vm_nics[0].attach].id
    }
  }

  # The release's NICs, the primary first, each on its network (default var.network) with its MAC
  # (default vSphere's); or one.
  dynamic "network_interface" {
    for_each = local.vm_nics
    content {
      network_id     = data.vsphere_network.nic[network_interface.value.attach].id
      use_static_mac = network_interface.value.mac != ""
      mac_address    = network_interface.value.mac != "" ? network_interface.value.mac : null
    }
  }

  # The OVA's disk, on its SATA controller, grown to disk_gib.
  disk {
    label           = "disk0"
    size            = local.disk_gib
    controller_type = "sata"
    unit_number     = 0
  }

  cdrom {
    datastore_id = data.vsphere_datastore.ds.id
    path         = vsphere_file.seed.destination_file
  }

  lifecycle {
    # The OVA is read once, at deployment: a later release's image is an upgrade, not a new VM.
    # The host and the datastore are where it is deployed: DRS and Storage DRS move it after.
    ignore_changes = [ovf_deploy, host_system_id, datastore_id]
  }
}

locals {
  # The address SSH reaches: vm_address, else the static one (the VM is not waited for here, so
  # the address its VMware tools report comes too late for this plan).
  address = coalesce(var.vm_address, try(split("/", var.address)[0], null))
}
