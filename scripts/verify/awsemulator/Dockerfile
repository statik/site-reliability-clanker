# The image of AWS Emulator for scripts/verify/aws-emulator-check.sh. AWS publishes no image:
# this is the Dockerfile of the user guide ("Getting started with Docker"), with the package
# that the check downloaded and verified, and with telemetry off.
FROM public.ecr.aws/amazonlinux/amazonlinux:2023-minimal
COPY aws-emulator.rpm /tmp/aws-emulator.rpm
RUN rpm -i /tmp/aws-emulator.rpm && rm /tmp/aws-emulator.rpm \
    && mkdir -p /home/emulator && chown 1000 /home/emulator
USER 1000
ENV HOME=/home/emulator EMULATOR_BIND_ADDRESS=0.0.0.0 EMULATOR_TELEMETRY=off
ENTRYPOINT ["aws-emulator", "--telemetry", "off"]
