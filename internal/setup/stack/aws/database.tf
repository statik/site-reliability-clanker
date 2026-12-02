# The database of the core. It holds all state of the control plane, so the instance of the
# core keeps nothing on its disk.

locals {
  database_port = 5432
  database_name = "clanker"
  database_user = "clanker"

  # The major version of PostgreSQL. RDS picks its current minor version. The parameter
  # group has the family of this version.
  database_major_version = "18"

  # The storage starts at this size and RDS grows it by itself up to the limit, when less
  # than 10 % is free. The wizard shows the price of the limit.
  database_storage_gib       = 20
  database_storage_limit_gib = 100

  # The core gives up a statement after this time. Its longest statements are the check of
  # the audit chain, which reads every event in one statement, and the change of the schema
  # when it starts, which has 30 seconds. A statement that runs for 5 minutes is stuck, for
  # example behind a lock, and holds the one connection of the core.
  database_statement_timeout = "5min"
}

# Letters and digits only: the password goes into a URL.
resource "random_password" "database" {
  length  = 40
  special = false
}

# 30-data names its database clanker-<env>, so this one has the suffix -core.
resource "aws_db_subnet_group" "core" {
  name       = "${local.name}-core"
  subnet_ids = var.private_subnet_ids
}

# The own parameter group of the database. Each parameter is dynamic: a change applies
# without a restart. RDS reads a group that is new to the instance only at a restart, which
# the installer makes before phase 2. A new major version needs a group of its family: the
# new group comes first, then the instance moves to it, then the old group goes.
resource "aws_db_parameter_group" "core" {
  name_prefix = "${local.name}-core-pg${local.database_major_version}-"
  family      = "postgres${local.database_major_version}"
  description = "The parameters of the database of the core"

  # A core that stops without closing its connection, as an instance of the core does when
  # it is replaced, leaves its session and its writer lock behind (#293). Without these
  # values the operating system ends that session after about two hours. With them,
  # PostgreSQL asks an idle client after 30 seconds, then every 10 seconds, and ends the
  # session after 3 answers that do not come: within about one minute.
  parameter {
    name         = "tcp_keepalives_idle"
    value        = "30"
    apply_method = "immediate"
  }

  parameter {
    name         = "tcp_keepalives_interval"
    value        = "10"
    apply_method = "immediate"
  }

  parameter {
    name         = "tcp_keepalives_count"
    value        = "3"
    apply_method = "immediate"
  }

  # In milliseconds. The transactions of the core last milliseconds, and its pool has one
  # connection. A session that waits in an open transaction for a minute is stuck, and it
  # holds its locks: PostgreSQL ends it.
  parameter {
    name         = "idle_in_transaction_session_timeout"
    value        = "60000"
    apply_method = "immediate"
  }

  # A session that waits longer than one second (deadlock_timeout) for a lock writes a line
  # with the process that holds the lock, for example a second core that waits for the
  # writer lock. The lines are in the PostgreSQL log of the instance in RDS.
  parameter {
    name         = "log_lock_waits"
    value        = "1"
    apply_method = "immediate"
  }

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_db_instance" "core" {
  identifier = "${local.name}-core"

  engine                     = "postgres"
  engine_version             = local.database_major_version
  auto_minor_version_upgrade = true
  instance_class             = var.database_instance_class
  parameter_group_name       = aws_db_parameter_group.core.name

  storage_type          = "gp3"
  allocated_storage     = local.database_storage_gib
  max_allocated_storage = local.database_storage_limit_gib
  storage_encrypted     = true

  db_name  = local.database_name
  port     = local.database_port
  username = local.database_user
  password = random_password.database.result

  db_subnet_group_name   = aws_db_subnet_group.core.name
  vpc_security_group_ids = [aws_security_group.database.id]
  publicly_accessible    = false
  # A standby in a second zone takes over when the instance or its zone fails. RDS adds or
  # removes it online.
  multi_az = var.database_multi_az

  # RDS keeps an automatic backup of each day and the log of each change for these days, so
  # the database can go back to any second of them (point-in-time restore).
  backup_retention_period = var.database_backup_days
  # RDS refuses to delete the database. The removal turns the protection off as its own
  # step, after the person confirmed the removal, and first takes a final snapshot by
  # itself when the person chose one: the destroy then takes none.
  deletion_protection      = true
  delete_automated_backups = true
  skip_final_snapshot      = true
  apply_immediately        = true
}

locals {
  # RDS for PostgreSQL requires TLS by default (rds.force_ssl). The option sets the
  # statement timeout on each connection of the core, as libpq and pgx both read it.
  database_url = format("postgres://%s:%s@%s:%d/%s?sslmode=require&%s", local.database_user,
    random_password.database.result, aws_db_instance.core.address, local.database_port,
  local.database_name, "options=-c%20statement_timeout%3D${local.database_statement_timeout}")
}

# Alarms on the database. The stack has no notification channel, so they have no action:
# CloudWatch shows their state, and the core can read them later with
# cloudwatch:DescribeAlarms on the names clanker-<env>-database-* and record an alarm in the
# state ALARM as a finding. Each one looks at 3 periods of 5 minutes, so a short peak does
# not count.
locals {
  database_alarms = {
    # RDS grows the storage when less than 10 % is free, at most once in 6 hours, up to the
    # limit. Less than 1 GiB free means that the growth did not come in time, or that the
    # storage reached its limit. A full storage stops each write.
    free-storage = {
      metric      = "FreeStorageSpace"
      statistic   = "Minimum"
      comparison  = "LessThanThreshold"
      threshold   = 1024 * 1024 * 1024
      description = "Less than 1 GiB of the storage of the database is free."
    }
    # A t4g class earns CPU credits below its baseline and spends them above it. RDS runs it
    # in the unlimited mode: without credits it keeps its speed and bills the extra CPU
    # time. A db.t4g.micro earns 12 credits an hour, so after a start or a change of the
    # class the balance is low for about two hours.
    cpu-credits = {
      metric      = "CPUCreditBalance"
      statistic   = "Minimum"
      comparison  = "LessThanThreshold"
      threshold   = 20
      description = "The database has almost no CPU credits: it runs above its baseline, and RDS bills the extra CPU time."
    }
    # The core holds two connections: its pool of one and the writer lock. More than 20 are
    # sessions that did not end, or a client that does not close its connections.
    connections = {
      metric      = "DatabaseConnections"
      statistic   = "Maximum"
      comparison  = "GreaterThanThreshold"
      threshold   = 20
      description = "The database has more than 20 connections; the core holds two."
    }
    # Below about 100 MiB of free memory the instance swaps and slows down.
    freeable-memory = {
      metric      = "FreeableMemory"
      statistic   = "Minimum"
      comparison  = "LessThanThreshold"
      threshold   = 100 * 1024 * 1024
      description = "The database has less than 100 MiB of free memory."
    }
  }
}

resource "aws_cloudwatch_metric_alarm" "database" {
  for_each = local.database_alarms

  alarm_name          = "${local.name}-database-${each.key}"
  alarm_description   = each.value.description
  namespace           = "AWS/RDS"
  metric_name         = each.value.metric
  dimensions          = { DBInstanceIdentifier = aws_db_instance.core.identifier }
  statistic           = each.value.statistic
  comparison_operator = each.value.comparison
  threshold           = each.value.threshold
  period              = 300
  evaluation_periods  = 3
}
